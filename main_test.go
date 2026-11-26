package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if body != nil {
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
		req.Body = io.NopCloser(&buf)
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, req)
	return w
}

func decodePairs(t *testing.T, w *httptest.ResponseRecorder) []nameTokenPair {
	t.Helper()
	var pairs []nameTokenPair
	if err := json.Unmarshal(w.Body.Bytes(), &pairs); err != nil {
		t.Fatalf("decoding pairs: %v", err)
	}
	return pairs
}

func sortedPairs(pairs []nameTokenPair) []nameTokenPair {
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].Name < pairs[j].Name })
	return pairs
}

func namesPayload() namesWrapper {
	return namesWrapper{Names: map[string][]string{
		"leo":    {"casu"},
		"sabina": {"leo"},
		"casu":   {},
	}}
}

func exhaustedNamesPayload() namesWrapper {
	return namesWrapper{Names: map[string][]string{
		"leo":    {"sabina"},
		"sabina": {"leo"},
	}}
}

func simpleNamesPayload() namesWrapper {
	return namesWrapper{Names: map[string][]string{
		"leo":    {},
		"sabina": {},
	}}
}

func TestCanGenerateLinks(t *testing.T) {
	w := do(t, "POST", "/matches", namesPayload())
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	pairs := sortedPairs(decodePairs(t, w))
	if len(pairs) != 3 {
		t.Fatalf("expected 3 pairs, got %d", len(pairs))
	}
	if pairs[0].Name != "casu" || pairs[1].Name != "leo" || pairs[2].Name != "sabina" {
		t.Fatalf("unexpected names: %+v", pairs)
	}
}

func TestExclusionsCannotExhaustAllNames(t *testing.T) {
	w := do(t, "POST", "/matches", exhaustedNamesPayload())
	if w.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var err struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &err); err != nil {
		t.Fatalf("decoding error body: %v", err)
	}
	if !strings.Contains(err.Detail, "contains all names") {
		t.Fatalf("unexpected detail: %q", err.Detail)
	}
}

func TestCanRevealMatch(t *testing.T) {
	pairs := sortedPairs(decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload())))
	first := pairs[0]

	w := do(t, "POST", "/matches/"+first.Token+"/reveal", nil)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var data struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatalf("decoding match: %v", err)
	}
	if data.Target != "sabina" {
		t.Fatalf("expected target sabina, got %q", data.Target)
	}
}

func TestCanRevealMatchOnlyOnce(t *testing.T) {
	pairs := sortedPairs(decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload())))
	first := pairs[0]

	firstResponse := do(t, "POST", "/matches/"+first.Token+"/reveal", nil)
	if firstResponse.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", firstResponse.Code, firstResponse.Body.String())
	}

	secondResponse := do(t, "POST", "/matches/"+first.Token+"/reveal", nil)
	if secondResponse.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", secondResponse.Code, secondResponse.Body.String())
	}
}

func TestRevealThrowsIfNotFound(t *testing.T) {
	w := do(t, "POST", "/matches/nonexistent-token/reveal", nil)
	if w.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var err struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &err); err != nil {
		t.Fatalf("decoding error body: %v", err)
	}
	if !strings.Contains(err.Detail, "token not found") {
		t.Fatalf("unexpected detail: %q", err.Detail)
	}
}

func TestCanClearMatches(t *testing.T) {
	do(t, "POST", "/matches", simpleNamesPayload())
	mu.Lock()
	if len(matches) == 0 {
		mu.Unlock()
		t.Fatal("expected matches to be populated")
	}
	mu.Unlock()

	w := do(t, "DELETE", "/matches", nil)
	if w.Code != 204 {
		t.Fatalf("expected 204, got %d: %s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(matches) != 0 {
		t.Fatalf("expected matches to be cleared, got %d", len(matches))
	}
}

func TestTooFewParticipantsRejected(t *testing.T) {
	w := do(t, "POST", "/matches", namesWrapper{Names: map[string][]string{
		"leo": {},
	}})
	if w.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var err struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &err); err != nil {
		t.Fatalf("decoding error body: %v", err)
	}
	if !strings.Contains(err.Detail, "at least 2 participants") {
		t.Fatalf("unexpected detail: %q", err.Detail)
	}
}

func TestUnknownExclusionRejected(t *testing.T) {
	w := do(t, "POST", "/matches", namesWrapper{Names: map[string][]string{
		"leo":    {"ghost"},
		"sabina": {},
	}})
	if w.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var err struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &err); err != nil {
		t.Fatalf("decoding error body: %v", err)
	}
	if !strings.Contains(err.Detail, "not in the roster") {
		t.Fatalf("unexpected detail: %q", err.Detail)
	}
}

func TestTargetsAreAllUnique(t *testing.T) {
	pairs := decodePairs(t, do(t, "POST", "/matches", namesWrapper{Names: map[string][]string{
		"a": {}, "b": {}, "c": {}, "d": {},
	}}))
	if len(pairs) != 4 {
		t.Fatalf("expected 4 pairs, got %d", len(pairs))
	}
	targets := make(map[string]int)
	for _, p := range pairs {
		w := do(t, "POST", "/matches/"+p.Token+"/reveal", nil)
		if w.Code != 200 {
			t.Fatalf("expected 200 for %s, got %d: %s", p.Name, w.Code, w.Body.String())
		}
		var data struct {
			Target string `json:"target"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatalf("decoding match for %s: %v", p.Name, err)
		}
		targets[data.Target]++
	}
	if len(targets) != 4 {
		t.Fatalf("expected 4 unique targets, got %d: %v", len(targets), targets)
	}
	for target, count := range targets {
		if count != 1 {
			t.Fatalf("target %s appears %d times, want 1", target, count)
		}
	}
}

func fetchTarget(t *testing.T, token string) (int, string) {
	t.Helper()
	w := do(t, "POST", "/matches/"+token+"/reveal", nil)
	if w.Code != http.StatusOK {
		return w.Code, ""
	}
	var data struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatalf("decoding match: %v", err)
	}
	return w.Code, data.Target
}

func TestFindMatchingIsPerfectAndHonorsExclusions(t *testing.T) {
	roster := map[string][]string{
		"a": {"b"},
		"b": {"c"},
		"c": {"a"},
		"d": {},
	}
	excluded := map[string]map[string]bool{
		"a": {"b": true},
		"b": {"c": true},
		"c": {"a": true},
		"d": {},
	}

	for run := 0; run < 50; run++ {
		matching, err := findMatching(roster)
		if err != nil {
			t.Fatalf("run %d: unexpected error: %v", run, err)
		}
		if len(matching) != len(roster) {
			t.Fatalf("run %d: got %d assignments, want %d: %v", run, len(matching), len(roster), matching)
		}
		seen := make(map[string]bool, len(roster))
		for giver, target := range matching {
			if target == giver {
				t.Fatalf("run %d: %s matched with themselves", run, giver)
			}
			if excluded[giver][target] {
				t.Fatalf("run %d: %s matched with excluded %s", run, giver, target)
			}
			if seen[target] {
				t.Fatalf("run %d: target %s assigned twice: %v", run, target, matching)
			}
			seen[target] = true
		}
	}
}

func TestFindMatchingReportsImpossibleRoster(t *testing.T) {
	// b and c can only target each other, leaving a without a unique target.
	roster := map[string][]string{
		"a": {},
		"b": {"a"},
		"c": {"a"},
	}
	if _, err := findMatching(roster); !errors.Is(err, errNoMatching) {
		t.Fatalf("expected errNoMatching, got %v", err)
	}
}

func TestExclusionsAreHonoredOverTheAPI(t *testing.T) {
	roster := namesPayload().Names
	pairs := decodePairs(t, do(t, "POST", "/matches", namesPayload()))
	for _, pair := range pairs {
		code, target := fetchTarget(t, pair.Token)
		if code != http.StatusOK {
			t.Fatalf("reveal for %s returned %d", pair.Name, code)
		}
		if target == pair.Name {
			t.Fatalf("%s matched with themselves", pair.Name)
		}
		for _, excluded := range roster[pair.Name] {
			if target == excluded {
				t.Fatalf("%s matched with excluded %s", pair.Name, excluded)
			}
		}
	}
}

func TestConcurrentRevealsConsumeTokenOnlyOnce(t *testing.T) {
	pairs := decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload()))
	token := pairs[0].Token

	mux := newMux()
	const requests = 32
	var succeeded, rejected atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("POST", "/matches/"+token+"/reveal", nil))
			switch w.Code {
			case http.StatusOK:
				succeeded.Add(1)
			case http.StatusBadRequest:
				rejected.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", w.Code, w.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := succeeded.Load(); got != 1 {
		t.Fatalf("expected exactly 1 successful reveal, got %d", got)
	}
	if got := rejected.Load(); got != requests-1 {
		t.Fatalf("expected %d rejected reveals, got %d", requests-1, got)
	}
}

func TestNewGameInvalidatesPreviousGameTokens(t *testing.T) {
	oldPairs := decodePairs(t, do(t, "POST", "/matches", namesPayload()))

	newPairs := decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload()))
	if len(newPairs) != 2 {
		t.Fatalf("expected 2 new pairs, got %d", len(newPairs))
	}

	for _, pair := range oldPairs {
		if code, _ := fetchTarget(t, pair.Token); code != http.StatusBadRequest {
			t.Fatalf("stale token for %s returned %d, want 400", pair.Name, code)
		}
	}
	for _, pair := range newPairs {
		if code, target := fetchTarget(t, pair.Token); code != http.StatusOK {
			t.Fatalf("new token for %s returned %d, want 200", pair.Name, code)
		} else if target == pair.Name {
			t.Fatalf("%s matched with themselves in the new game", pair.Name)
		}
	}
}

func TestNamesAndExclusionsAreTrimmed(t *testing.T) {
	w := do(t, "POST", "/matches", namesWrapper{Names: map[string][]string{
		"  Leo  ": {" Sabina "},
		"Sabina":  {},
		"Casu":    {},
	}})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	pairs := decodePairs(t, w)
	names := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		names[pair.Name] = pair.Token
	}
	if len(names) != 3 || names["Leo"] == "" || names["Sabina"] == "" || names["Casu"] == "" {
		t.Fatalf("unexpected normalized names: %v", names)
	}
	code, target := fetchTarget(t, names["Leo"])
	if code != http.StatusOK || target != "Casu" {
		t.Fatalf("expected Leo -> Casu, got %d %q", code, target)
	}
}

func TestNamesCollidingAfterTrimAreRejected(t *testing.T) {
	w := do(t, "POST", "/matches", namesWrapper{Names: map[string][]string{
		"Leo":   {},
		" Leo ": {},
	}})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "duplicate name") {
		t.Fatalf("unexpected detail: %s", w.Body.String())
	}
}

// Link-preview crawlers and browser prefetches only issue GETs, so they must
// not be able to spend a participant's one-time link.
func TestPrefetchGETDoesNotConsumeToken(t *testing.T) {
	pairs := decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload()))
	token := pairs[0].Token

	req := httptest.NewRequest("GET", "/matches/"+token, nil)
	req.Header.Set("Purpose", "prefetch")
	req.Header.Set("Sec-Purpose", "prefetch")
	req.Header.Set("User-Agent", "WhatsApp/2.24")
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "target") {
		t.Fatalf("GET leaked a target: %s", w.Body.String())
	}

	if code, target := fetchTarget(t, token); code != http.StatusOK || target == "" {
		t.Fatalf("token did not survive a prefetch GET: got %d %q", code, target)
	}
}

func TestUnknownTokenIsAClientError(t *testing.T) {
	w := do(t, "POST", "/matches/does-not-exist/reveal", nil)
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("expected a 4xx status, got %d", w.Code)
	}
	// TODO: tighten this to 404 when API status codes are cleaned up.
	if !strings.Contains(w.Body.String(), "token not found") {
		t.Fatalf("unexpected detail: %s", w.Body.String())
	}
}

func TestCORSPreflightIsAllowed(t *testing.T) {
	pairs := decodePairs(t, do(t, "POST", "/matches", simpleNamesPayload()))
	token := pairs[0].Token

	req := httptest.NewRequest("OPTIONS", "/matches/"+token+"/reveal", nil)
	req.Header.Set("Origin", "http://localhost:4200")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type")
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for preflight, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("unexpected allow-origin %q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "POST") {
		t.Fatalf("unexpected allow-methods %q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "content-type" {
		t.Fatalf("unexpected allow-headers %q", got)
	}

	// Preflight must not spend the token.
	if code, _ := fetchTarget(t, token); code != http.StatusOK {
		t.Fatalf("preflight consumed the token: got %d", code)
	}
}

func TestCORSHeadersArePresentOnAPIResponses(t *testing.T) {
	for _, w := range []*httptest.ResponseRecorder{
		do(t, "POST", "/matches", simpleNamesPayload()),
		do(t, "POST", "/matches/unknown/reveal", nil),
	} {
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("expected allow-origin *, got %q", got)
		}
	}
}
