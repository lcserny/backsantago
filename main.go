package main

import (
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"sync"
)

const (
	appName = "backsanta"
	port    = 7070

	maxBodyBytes = 1 << 20 // 1 MB request body limit
)

var (
	mu      sync.Mutex
	matches = make(map[string]string) // token -> target name
)

type nameTokenPair struct {
	Name  string `json:"name"`
	Token string `json:"token"`
}

type namesWrapper struct {
	Names map[string][]string `json:"names"`
}

type apiError struct {
	code   int
	detail string
}

// newUUID generates a UUID v4 string using only the standard library.
func newUUID() (string, error) {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 1
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	), nil
}

// validateNames checks the roster and returns a normalized copy: names and
// exclusions are trimmed and duplicate exclusions are removed, so that
// " Leo " and "Leo" refer to the same participant.
func validateNames(names map[string][]string) (map[string][]string, *apiError) {
	if len(names) < 2 {
		return nil, &apiError{400, "at least 2 participants are required"}
	}

	normalized := make(map[string][]string, len(names))
	for name, excludes := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, &apiError{400, "empty name in roster"}
		}
		if _, exists := normalized[name]; exists {
			return nil, &apiError{400, fmt.Sprintf("duplicate name %q in roster", name)}
		}

		clean := make([]string, 0, len(excludes))
		seen := make(map[string]bool, len(excludes))
		for _, e := range excludes {
			e = strings.TrimSpace(e)
			if e == "" {
				return nil, &apiError{400, "empty name in exclusion list"}
			}
			if !seen[e] {
				seen[e] = true
				clean = append(clean, e)
			}
		}
		normalized[name] = clean
	}

	for name, excludes := range normalized {
		for _, e := range excludes {
			if _, ok := normalized[e]; !ok {
				return nil, &apiError{400, fmt.Sprintf("exclusion %q for %s is not in the roster", e, name)}
			}
		}
	}
	return normalized, nil
}

// secureShuffle randomizes a slice in place using a cryptographically secure source.
func secureShuffle[T any](xs []T) error {
	for i := len(xs) - 1; i > 0; i-- {
		j, err := crand.Int(crand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		k := int(j.Int64())
		xs[i], xs[k] = xs[k], xs[i]
	}
	return nil
}

var errNoMatching = errors.New("no assignment satisfies all exclusions")

// findMatching builds a perfect matching between givers and receivers using
// randomized augmenting paths (Kuhn's algorithm). Unlike repeated random
// permutations, this finds a valid assignment whenever one exists.
func findMatching(names map[string][]string) (map[string]string, error) {
	people := make([]string, 0, len(names))
	for name := range names {
		people = append(people, name)
	}
	if err := secureShuffle(people); err != nil {
		return nil, err
	}

	candidates := make(map[string][]string, len(names))
	for _, giver := range people {
		excluded := make(map[string]bool, len(names[giver])+1)
		excluded[giver] = true
		for _, e := range names[giver] {
			excluded[e] = true
		}
		allowed := make([]string, 0, len(names)-len(excluded))
		for _, target := range people {
			if !excluded[target] {
				allowed = append(allowed, target)
			}
		}
		if len(allowed) == 0 {
			return nil, errNoMatching
		}
		if err := secureShuffle(allowed); err != nil {
			return nil, err
		}
		candidates[giver] = allowed
	}

	// receiver -> current giver
	assigned := make(map[string]string, len(names))
	var augment func(giver string, seen map[string]bool) bool
	augment = func(giver string, seen map[string]bool) bool {
		for _, target := range candidates[giver] {
			if seen[target] {
				continue
			}
			seen[target] = true
			previous, taken := assigned[target]
			if !taken || augment(previous, seen) {
				assigned[target] = giver
				return true
			}
		}
		return false
	}

	for _, giver := range people {
		if !augment(giver, make(map[string]bool)) {
			return nil, errNoMatching
		}
	}

	matching := make(map[string]string, len(names))
	for target, giver := range assigned {
		matching[giver] = target
	}
	return matching, nil
}

// generateMatches assigns each person a unique random target, honoring their
// exclusion list, and installs the resulting one-time tokens as the active game.
func generateMatches(names map[string][]string) ([]nameTokenPair, *apiError) {
	// A roster where someone excluded everyone (including themselves) is a
	// client error; report it before attempting to find a matching.
	for name, excludes := range names {
		excluded := make(map[string]bool, len(excludes)+1)
		excluded[name] = true
		for _, e := range excludes {
			excluded[e] = true
		}
		if len(excluded) == len(names) {
			return nil, &apiError{400, fmt.Sprintf("Exclude list for %s contains all names", name)}
		}
	}

	matching, err := findMatching(names)
	if err != nil {
		log.Printf("could not generate valid pairings: %v", err)
		return nil, &apiError{500, "could not generate valid pairings"}
	}

	candidate := make(map[string]string, len(names))
	participants := make([]nameTokenPair, 0, len(names))
	for giver, target := range matching {
		token, err := newUUID()
		if err != nil {
			return nil, &apiError{500, "failed to generate token"}
		}
		candidate[token] = target
		participants = append(participants, nameTokenPair{Name: giver, Token: token})
	}

	mu.Lock()
	matches = candidate
	mu.Unlock()

	return participants, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]any{
		"status": status,
		"type":   "HTTPException",
		"detail": detail,
	})
}

func handlePostMatches(w http.ResponseWriter, r *http.Request) {
	// Limit the request body to guard against oversized payloads.
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

	var body namesWrapper
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}

	names, err := validateNames(body.Names)
	if err != nil {
		writeError(w, err.code, err.detail)
		return
	}

	pairs, err := generateMatches(names)
	if err != nil {
		writeError(w, err.code, err.detail)
		return
	}
	writeJSON(w, 200, pairs)
}

// handleRevealMatch consumes a token and returns its match. Revealing is an
// explicit POST so that link-preview crawlers and browser prefetches, which
// only issue GETs, cannot spend a participant's one-time link.
func handleRevealMatch(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")

	mu.Lock()
	target, ok := matches[token]
	if ok {
		delete(matches, token) // tokens are single-use
	}
	mu.Unlock()

	if !ok {
		writeError(w, 400, "token not found")
		return
	}
	writeJSON(w, 200, map[string]string{"target": target})
}

func handleDeleteMatches(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	matches = make(map[string]string)
	mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// withCORS mirrors the Python server's CORSMiddleware: every origin may call
// the API without credentials, and preflight requests are answered directly.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Add("Vary", "Origin")

		if requested := r.Header.Get("Access-Control-Request-Headers"); requested != "" {
			w.Header().Set("Access-Control-Allow-Headers", requested)
		} else {
			w.Header().Set("Access-Control-Allow-Headers", "*")
		}
		w.Header().Set("Access-Control-Max-Age", "600")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /matches", handlePostMatches)
	mux.HandleFunc("POST /matches/{token}/reveal", handleRevealMatch)
	mux.HandleFunc("DELETE /matches", handleDeleteMatches)
	return withCORS(mux)
}

func main() {
	log.SetPrefix(appName + ": ")
	log.Printf("%s server starting on :%d", appName, port)
	if err := http.ListenAndServe(fmt.Sprintf("0.0.0.0:%d", port), newMux()); err != nil {
		log.Fatalf("%s server failed: %v", appName, err)
	}
}
