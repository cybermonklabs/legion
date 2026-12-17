package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// burstQuota is the model group's deployment's tokens a minute: a few Defines' charges, and
	// fewer than burstSize.
	burstQuota = 200_000
	burstSize  = 8
	// firstCallsTake is how long, on the pacer's clock, the stand-in takes to answer the calls
	// the quota serves at once.
	firstCallsTake = 3 * time.Second
)

// heldModel is a front door to the stand-in model: it keeps the pacer's time at each request's
// arrival, with the characters of its prompt, and holds the request until the test opens the
// door.
type heldModel struct {
	url     string
	now     func() time.Time
	open    chan struct{}
	arrived chan arrival
}

// arrival is one request at the front door: when it came, on the pacer's clock, and its prompt's
// characters, its system prompt and its user message, as the pacer counts them.
type arrival struct {
	at    time.Time
	runes int
}

func newHeldModel(t *testing.T, standIn string, now func() time.Time) *heldModel {
	t.Helper()
	target, err := url.Parse(standIn)
	if err != nil {
		t.Fatalf("read the stand-in's URL: %v", err)
	}
	held := &heldModel{now: now, open: make(chan struct{}), arrived: make(chan arrival, burstSize)}
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		held.arrived <- arrival{at: held.now(), runes: promptRunes(body)}
		select {
		case <-held.open:
		case <-r.Context().Done():
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	held.url = server.URL
	return held
}

// promptRunes is the characters of a Chat Completions request's messages, each content a string
// or a list of text parts.
func promptRunes(body []byte) int {
	var request struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return 0
	}
	runes := 0
	for _, message := range request.Messages {
		switch content := message.Content.(type) {
		case string:
			runes += utf8.RuneCountInString(content)
		case []any:
			for _, part := range content {
				if part, ok := part.(map[string]any); ok {
					text, _ := part["text"].(string)
					runes += utf8.RuneCountInString(text)
				}
			}
		}
	}
	return runes
}

// burstReply is the stand-in's definition of `store`: 1,200 characters, which it counts as 300
// output tokens.
func burstReply(t *testing.T) string {
	t.Helper()
	shell := func(meaning string) string {
		encoded, err := json.Marshal(map[string]any{"definitions": []any{map[string]any{"words": "store", "meaning": meaning, "links": []string{}}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	meaning := strings.Repeat("The table where a held text waits until it posts. ", 30)[:1200-len(shell(""))]
	return shell(strings.TrimSpace(meaning) + ".")
}

// refillTime is how long a deployment of perMinute tokens a minute takes to refill tokens.
func refillTime(tokens, perMinute int) time.Duration {
	return time.Duration(tokens) * time.Minute / time.Duration(perMinute)
}

// waitsWithoutSettlement is the longest wait of reservations of charges, made at once in that
// order on a deployment of quota tokens a minute, none of them settled: the control of the burst.
func waitsWithoutSettlement(t *testing.T, charges []int, quota int) time.Duration {
	t.Helper()
	now := time.Now()
	pacer := modelpace.New(modelpace.Config{
		Quotas: map[string]int{"reviewer": quota},
		Now:    func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		},
	})
	share := pacer.Join(modelpace.Share{Deployment: modelpace.Deployment{Kind: "openai-chat", Host: "stand-in", Name: "reviewer"}})
	var longest time.Duration
	start := now
	for _, charge := range charges {
		if _, err := share.Reserve(t.Context(), 0, charge); err != nil {
			t.Fatalf("reserve %d tokens: %v", charge, err)
		}
		longest = now.Sub(start)
	}
	return longest
}

// A burst of Defines waits only until the first calls end. The pacer charges each call its whole
// reply bound when it starts, so a quota of 200,000 tokens a minute serves only a few Defines at
// once; each of those ends, after 3 s on the pacer's clock, with 300 output tokens the stand-in
// reports, and its settlement gives the rest of its charge back. The others reach the stand-in at
// that moment, not when the quota would have refilled. The waits are read at the stand-in's door,
// on the pacer's clock, from outside the pacer; which calls fit at once is computed from each
// request's own prompt. The control: the same charges, none settled, wait for the refill.
func TestABurstOfDefinesWaitsOnlyUntilTheFirstCallsSettle(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pacer := modelpace.New(modelpace.Config{Quotas: map[string]int{"reviewer": burstQuota}, Now: fake.Now, Sleep: fake.Sleep})
	share := pacer.Join(modelpace.Share{Deployment: modelpace.Deployment{Kind: "openai-chat", Host: "stand-in", Name: "reviewer"}})
	stand := modeltest.New(t, modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: burstReply(t)}})
	held := newHeldModel(t, stand.URL, fake.Now)
	listenerURL, listener := newRewriteListener(t)
	group := standInModel(held.url)
	group.Pace = share
	group.Timeout = 10 * time.Minute
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: group, Rules: reviewer.DefaultRules}),
		envoyURL:      listenerURL, envoyTimeout: 2 * time.Second,
	})
	rig := &rewriteRig{t: t, handler: handler, database: database, served: served, stand: stand, listener: listener}
	rig.issue = createInteractionIssue(t, handler, "RWD", "Rewrite issue", "The store holds the held texts.\n").Key
	id := rig.ask(rewriteQuestion + " The store holds it.")
	requests := make([]*http.Request, burstSize)
	for i := range requests {
		requests[i] = newDispatchRequest(t, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": id, "words": []string{"store"}}, "alice")
	}

	start := fake.Now()
	answers := make(chan *httptest.ResponseRecorder, burstSize)
	for _, request := range requests {
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	// Every Define has either reached the door or waits on the pacer, whose clock stands still.
	var first []arrival
	testwait.Until(t, "every Define of the burst at the stand-in's door or asleep on the pacer", func() (string, bool) {
		for drained := false; !drained; {
			select {
			case came := <-held.arrived:
				first = append(first, came)
			default:
				drained = true
			}
		}
		waiting := len(fake.Armed())
		return "", len(first)+waiting == burstSize
	})
	charge := func(came arrival) int { return modelpace.Charge(came.runes, reviewer.DefaultOutputTokens) }
	spent := 0
	for _, came := range first {
		if !came.at.Equal(start) {
			t.Errorf("a call the quota served at once reached the stand-in after %s", came.at.Sub(start))
		}
		spent += charge(came)
	}
	if len(first) == 0 || len(first) == burstSize || spent > burstQuota {
		t.Fatalf("%d of %d Defines reached the stand-in at once, charged %d of a quota of %d: the burst does not fill the quota", len(first), burstSize, spent, burstQuota)
	}
	if left := burstQuota - spent; left+burstQuota*int(firstCallsTake/time.Second)/60 >= charge(first[0]) {
		t.Fatalf("the %d tokens the first calls leave, and what refills while they run, serve a call of %d: the burst cannot tell a refund from the refill", left, charge(first[0]))
	}

	fake.Advance(firstCallsTake)
	close(held.open)
	rest := make([]arrival, 0, burstSize-len(first))
	for len(rest) < burstSize-len(first) {
		rest = append(rest, testwait.Receive(t, "a waiting Define's request at the stand-in", held.arrived))
	}
	charges := make([]int, 0, burstSize)
	for _, came := range first {
		charges = append(charges, charge(came))
	}
	for _, came := range rest {
		if spent+charge(came) <= burstQuota {
			t.Errorf("a call of %d waited though the quota held %d after the calls served at once", charge(came), burstQuota-spent)
		}
		if waited := came.at.Sub(start); waited != firstCallsTake {
			t.Errorf("a call the quota could not serve at once waited %s, want the %s the first calls took", waited, firstCallsTake)
		}
		charges = append(charges, charge(came))
	}
	for range burstSize {
		response := testwait.Receive(t, "a Define's answer", answers)
		if response.Code != http.StatusCreated {
			t.Fatalf("a Define answered %d %s, want 201", response.Code, response.Body.String())
		}
		if defined := decodeBody[definitionRead](t, response); defined.Failure != "" || len(defined.Definitions) != 1 {
			t.Fatalf("a Define answered %+v, want the stand-in's one definition", defined)
		}
	}

	refill := 0
	for _, c := range charges {
		refill += c
	}
	floor := refillTime(refill-burstQuota, burstQuota)
	if longest := waitsWithoutSettlement(t, charges, burstQuota); longest < floor || longest <= firstCallsTake {
		t.Errorf("the same charges, none settled, wait at most %s, want at least %s, the refill of all but the quota, and more than the %s the burst waited", longest, floor, firstCallsTake)
	}
}
