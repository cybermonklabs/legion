package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func sealedToken(t *testing.T, key, kind, owner, token string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return "gh1:" + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, []byte(token), []byte(kind+"\x00"+owner)))
}

// A connection's GitHub tokens are stored sealed under a random nonce, so the two sides' values differ
// whatever they hold. The run opens each with the worlds' key and compares the tokens: one of another
// connection or kind, or under another key, does not open, and differs.
func TestASealedTokenIsOpenedAndTheTokenItHoldsCompared(t *testing.T) {
	t.Parallel()
	const owner = "16:https://accounts8:alice-id:4242"
	baseMint, another, headMint := "ghu_"+strings.Repeat("16", 18), "ghu_"+strings.Repeat("99", 18), "ghu_"+strings.Repeat("77", 18)
	key, other := strings.Repeat("k", 32), strings.Repeat("o", 32)
	seal := func(token string) string { return sealedToken(t, key, "access", owner, token) }
	stored := func(access any) []comparison.Change {
		return []comparison.Change{{Table: "github_connections", Op: "INSERT", New: row("issuer", "https://accounts", "subject", "alice-id", "github_user_id", json.Number("4242"),
			"access_token", access)}}
	}
	shapes := map[string]comparison.Table{"github_connections": {Name: "github_connections", Key: []string{"issuer", "subject"}}}
	const column = "table github_connections column access_token"
	for _, tc := range []struct {
		name        string
		left, right any
		want        []string
	}{
		{"one token, sealed twice", seal("a fixed token"), seal("a fixed token"), nil},
		{"another token under a valid seal", seal("a fixed token"), seal("a wrong token"), []string{column}},
		{"a token of another connection", seal("a fixed token"), sealedToken(t, key, "access", "16:https://accounts6:bob-id:4242", "a fixed token"), []string{column}},
		{"a refresh token in the access token's place", seal("a fixed token"), sealedToken(t, key, "refresh", owner, "a fixed token"), []string{column}},
		{"a token under another key", seal("a fixed token"), sealedToken(t, other, "access", owner, "a fixed token"), []string{column}},
		{"a token stored in the clear", seal("a fixed token"), "a fixed token", []string{column}},
		{"a token on one side alone", seal("a fixed token"), nil, []string{column}},
		{"two tokens neither of which opens", sealedToken(t, other, "access", owner, "a fixed token"), sealedToken(t, other, "access", owner, "a fixed token"), []string{column}},
		{"no token on either side", nil, nil, nil},
		{"a token each side's GitHub minted", seal(baseMint), seal(headMint), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			run.SetGitHubTokenKey([]byte(key))
			namedOnly(t, run.Rows(shapes, stored(tc.left), stored(tc.right)), tc.want...)
		})
	}
	t.Run("named as a sealed token", func(t *testing.T) {
		t.Parallel()
		run := onePlainRequest()
		run.SetGitHubTokenKey([]byte(key))
		namedOnly(t, run.Rows(shapes, stored(seal("a fixed token")), stored(seal("a fixed token"))))
		if passed := run.Passed(); len(passed) != 1 || passed[0].Place != column {
			t.Errorf("a token sealed twice is named as %+v, want one field at %q", passed, column)
		}
	})
	t.Run("sealed again by an update", func(t *testing.T) {
		t.Parallel()
		run := onePlainRequest()
		run.SetGitHubTokenKey([]byte(key))
		again := func() []comparison.Change {
			written := stored(seal("a fixed token"))
			written[0].Op, written[0].Old = "UPDATE", stored(seal("a fixed token"))[0].New
			return written
		}
		namedOnly(t, run.Rows(shapes, again(), again()))
		if passed := run.Passed(); len(passed) != 1 || passed[0].Place != column {
			t.Errorf("a token sealed again is named as %+v, want one field at %q", passed, column)
		}
	})
	t.Run("a minted token that later names another", func(t *testing.T) {
		t.Parallel()
		run := onePlainRequest()
		run.SetGitHubTokenKey([]byte(key))
		namedOnly(t, run.Rows(shapes, stored(seal(baseMint)), stored(seal(headMint))))
		namedOnly(t, run.Rows(shapes, stored(seal(baseMint)), stored(seal(another))), column)
	})
}

func fixtureQuestionMapKey() []byte {
	return auth.SingleSigningKey("signing-key").Derive("dispatch question-map etag v1")[0]
}

func withTagControl(t *testing.T, s *sideServers, lookup func(tag string) ([]byte, bool)) {
	t.Helper()
	upstream := s.control
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/question-map-tag" {
			body, _ := io.ReadAll(r.Body)
			aad, ok := lookup(string(body))
			if !ok {
				http.Error(w, "the question-map ETag has no captured producer context", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sidebyside.QuestionMapTagContext{AAD: aad})
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer res.Body.Close()
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	testcleanup.Add(t, proxy.Close)
	s.control = proxy.URL
}

func runQuestionMapPair(t *testing.T, left, right *stub, requests []sidebyside.Request) (*runLog, error) {
	t.Helper()
	ctx := t.Context()
	sides := [2]*sideServers{left.sideServers, right.sideServers}
	sides[comparison.Head].which = comparison.Head
	shapes, err := tableShapes(ctx, sides[comparison.Base].pool)
	if err != nil {
		t.Fatal(err)
	}
	log := newRunLog(nil)
	log.Requests = requests
	r := &runner{cmp: newComparer(), client: newClient(), sides: sides, shapes: shapes, log: log}
	return log, r.sendAll(ctx, requests)
}

func serveQuestionMapAnswer(s *stub, tag string) {
	s.mux.HandleFunc("GET /api/v1/references/questions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", tag)
		_, _ = w.Write([]byte(`{"questions":[]}`))
	})
}

func TestAQuestionMapsTagOpensThroughTheRunnerAndComparesWhatItHolds(t *testing.T) {
	t.Parallel()
	key := fixtureQuestionMapKey()
	const document = "b719d43c-110a-4abc-87b2-602d56cde614"
	aad := []byte("trees=true\nparser=1\nbuild=\"\"\nroute=\"/api/v1/references/questions\"\nkind=\"artifact\"\nid=\"" + document + "\"\ncred=\"user:alice\"\n")
	newRequest := func() []sidebyside.Request {
		return []sidebyside.Request{{
			Mount: "GET /api/v1/references/questions", Caller: "cookie",
			Method: http.MethodGet, Target: "/api/v1/references/questions",
			Answer: &sidebyside.Answer{Status: http.StatusOK},
		}}
	}

	t.Run("one state sealed twice", func(t *testing.T) {
		t.Parallel()
		left, right := newStub(t, ""), newStub(t, "")
		leftTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
		rightTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
		left.tagKey, right.tagKey = key, key
		serveQuestionMapAnswer(left, leftTag)
		serveQuestionMapAnswer(right, rightTag)
		withTagControl(t, left.sideServers, func(tag string) ([]byte, bool) { return aad, tag == leftTag })
		withTagControl(t, right.sideServers, func(tag string) ([]byte, bool) { return aad, tag == rightTag })
		log, err := runQuestionMapPair(t, left, right, newRequest())
		if err != nil {
			t.Fatal(err)
		}
		noneFound(t, log)
	})

	t.Run("two different states", func(t *testing.T) {
		t.Parallel()
		left, right := newStub(t, ""), newStub(t, "")
		leftTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
		rightTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":5}`)
		left.tagKey, right.tagKey = key, key
		serveQuestionMapAnswer(left, leftTag)
		serveQuestionMapAnswer(right, rightTag)
		withTagControl(t, left.sideServers, func(tag string) ([]byte, bool) { return aad, tag == leftTag })
		withTagControl(t, right.sideServers, func(tag string) ([]byte, bool) { return aad, tag == rightTag })
		log, err := runQuestionMapPair(t, left, right, newRequest())
		if err != nil {
			t.Fatal(err)
		}
		namedOnly(t, log.Differences, "header Etag")
	})

	t.Run("one state sealed for another credential", func(t *testing.T) {
		t.Parallel()
		left, right := newStub(t, ""), newStub(t, "")
		others := bytes.Replace(aad, []byte("user:alice"), []byte("user:bob"), 1)
		leftTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
		rightTag := sealedMap(t, key, others, `{"d":"`+document+`","dr":4}`)
		left.tagKey, right.tagKey = key, key
		serveQuestionMapAnswer(left, leftTag)
		serveQuestionMapAnswer(right, rightTag)
		withTagControl(t, left.sideServers, func(tag string) ([]byte, bool) { return aad, tag == leftTag })
		withTagControl(t, right.sideServers, func(tag string) ([]byte, bool) { return others, tag == rightTag })
		log, err := runQuestionMapPair(t, left, right, newRequest())
		if err != nil {
			t.Fatal(err)
		}
		if len(log.Differences) == 0 {
			t.Error("a map sealed for alice on the base and for bob on the head is no difference")
		}
	})
}

func TestAQuestionMapsTagThatCannotOpenEndsTheRunNonZero(t *testing.T) {
	t.Parallel()
	key := fixtureQuestionMapKey()
	const (
		document = "b719d43c-110a-4abc-87b2-602d56cde614"
		mount    = "GET /api/v1/references/questions"
		caller   = "cookie"
	)
	aad := []byte("trees=true\nparser=1\nbuild=\"\"\nroute=\"/api/v1/references/questions\"\nkind=\"artifact\"\nid=\"" + document + "\"\ncred=\"user:alice\"\n")
	validHeadTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
	if plain, err := sidebyside.OpenQuestionMapTag(key, aad, validHeadTag); err != nil || string(plain) != `{"d":"`+document+`","dr":4}` {
		t.Fatal("the unaltered fixture did not authenticate to its state")
	}
	t.Run("unaltered runner control", func(t *testing.T) {
		left, right := newStub(t, ""), newStub(t, "")
		left.tagKey, right.tagKey = key, key
		serveQuestionMapAnswer(left, validHeadTag)
		serveQuestionMapAnswer(right, validHeadTag)
		withTagControl(t, left.sideServers, func(tag string) ([]byte, bool) { return aad, tag == validHeadTag })
		withTagControl(t, right.sideServers, func(tag string) ([]byte, bool) { return aad, tag == validHeadTag })
		log, err := runQuestionMapPair(t, left, right, []sidebyside.Request{{
			Mount: mount, Caller: caller, Method: http.MethodGet, Target: "/api/v1/references/questions",
			Answer: &sidebyside.Answer{Status: http.StatusOK},
		}})
		if err != nil {
			t.Fatal("the unaltered runner fixture did not complete")
		}
		noneFound(t, log)
	})
	held, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(validHeadTag, `"qm3.`), `"`))
	if err != nil {
		t.Fatal(err)
	}
	held[len(held)-1] ^= 1
	alteredTag := `"qm3.` + base64.RawURLEncoding.EncodeToString(held) + `"`

	secrets := []string{
		string(key),
		base64.RawURLEncoding.EncodeToString(key),
		hex.EncodeToString(key),
		string(aad),
		base64.RawURLEncoding.EncodeToString(aad),
		"cred=",
		document,
	}

	const authenticationError = "the question-map ETag does not open for its key and associated data"
	for _, tc := range []struct {
		name    string
		headTag string
		headKey []byte
		headAAD []byte
		hasAAD  bool
		want    string
	}{
		{"altered tag", alteredTag, key, aad, true, authenticationError},
		{"another associated data", validHeadTag, key, append(bytes.Clone(aad), 'x'), true, authenticationError},
		{"another key", validHeadTag, bytes.Repeat([]byte{'x'}, 32), aad, true, authenticationError},
		{"missing key", validHeadTag, nil, aad, true, "the question-map ETag needs a 32-byte key"},
		{"no captured associated data", validHeadTag, key, nil, false,
			"read the question-map ETag's captured context: the control server answered 400: the question-map ETag has no captured producer context\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left, right := newStub(t, ""), newStub(t, "")
			leftTag := sealedMap(t, key, aad, `{"d":"`+document+`","dr":4}`)
			left.tagKey, right.tagKey = key, tc.headKey
			serveQuestionMapAnswer(left, leftTag)
			serveQuestionMapAnswer(right, tc.headTag)
			withTagControl(t, left.sideServers, func(tag string) ([]byte, bool) { return aad, tag == leftTag })
			withTagControl(t, right.sideServers, func(tag string) ([]byte, bool) { return tc.headAAD, tc.hasAAD && tag == tc.headTag })
			_, err := runQuestionMapPair(t, left, right, []sidebyside.Request{{
				Mount: mount, Caller: caller,
				Method: http.MethodGet, Target: "/api/v1/references/questions",
				Answer: &sidebyside.Answer{Status: http.StatusOK},
			}})
			if err == nil {
				t.Fatal("want a run error when a question-map ETag cannot open")
			}
			var stdout, stderr bytes.Buffer
			if exit := conclude(t.TempDir(), report{}, err, &stdout, &stderr); exit != 2 {
				t.Fatalf("exit %d, want 2", exit)
			}
			text := stderr.String()
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Fatal("stderr leaked key, associated data or plaintext")
				}
			}
			if err.Error() != "request 0 ("+mount+" as "+caller+") on the head: "+tc.want {
				t.Fatal("the runner fixture failed at a different branch")
			}
			for _, want := range []string{mount, caller, "head"} {
				if !strings.Contains(text, want) {
					t.Errorf("stderr %q does not name %q", text, want)
				}
			}
		})
	}
}

func TestRunnerComparisonPropagatesMissingAuthenticatedStateBeforeEquality(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"GET /api/v1/references/questions", "GET /api/v2/me/marks"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			request := sidebyside.Request{Mount: route, Method: http.MethodGet, Target: strings.TrimPrefix(route, "GET ")}
			answered := jsonAnswer(http.StatusOK, `{"items":[],"private":"private-body"}`)
			answered.Header.Set("ETag", `"qm3.private-tag"`)
			answered.QuestionMapState, answered.QuestionMapAAD = json.RawMessage(`{"d":"private-state","dr":4}`), []byte("private-context")
			pair := [2]served{{answer: answered}, {answer: answered}}
			control := &runner{cmp: onePlainRequest(), log: newRunLog(nil)}
			if err := control.compare(0, request, pair); err != nil || len(control.log.Differences) != 0 {
				t.Fatal("the control pair with authenticated states did not compare equal")
			}
			pair[comparison.Head].answer.QuestionMapState = nil
			run := &runner{cmp: onePlainRequest(), log: newRunLog(nil)}
			err := run.compare(0, request, pair)
			if err == nil || len(run.log.Differences) != 0 {
				t.Fatal("missing authenticated state became equality or a difference row")
			}
			text := err.Error()
			for _, secret := range []string{"private-tag", "private-body", "private-state", "private-context"} {
				if strings.Contains(text, secret) {
					t.Fatal("the comparison error exposed a tag, response body or state")
				}
			}
			if text != "the head answer: the question-map ETag has no authenticated state" {
				t.Fatal("the runner comparison failed at a different branch")
			}
		})
	}
}
