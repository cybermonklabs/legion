package ciphertoken_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestAVerifierAsksForTheStoredPathOnlyWhereItIsMadeToAsk(t *testing.T) {
	const token = "a-token-of-a-session-on-native"
	type path struct {
		stored, problem, install, differs, only string
		place                                   *int64
	}
	told := path{"native", "another_list", "example-program 1.2.3 or later", "projects access", "legacy", new(int64(0))}
	for _, row := range []struct {
		name         string
		asks         bool
		serves       bool
		brokerBefore bool
		asked        []url.Values
		want         path
	}{
		{name: "a verifier that does not ask", asked: []url.Values{{"token": {token}}}},
		{name: "a verifier that asks", asks: true, asked: []url.Values{{"token": {token}, "envoy_path": {"stored"}}}, want: told},
		{name: "a verifier that asks a broker from before the question", asks: true, brokerBefore: true, asked: []url.Values{{"token": {token}, "envoy_path": {"stored"}}}},
		{name: "a verifier that serves asks a broker from before that word", asks: true, serves: true,
			asked: []url.Values{{"token": {token}, "envoy_path": {"stored"}}, {"token": {token}, "envoy_path": {"stored"}, "envoy_serves": {"legacy"}}}, want: told},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := newSigner(t)
			var mu sync.Mutex
			var forms []url.Values
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					http.Error(w, "unreadable form", http.StatusBadRequest)
					return
				}
				mu.Lock()
				forms = append(forms, r.PostForm)
				mu.Unlock()
				answer := liveToken(caller.jkt, time.Hour)
				if r.PostForm.Get("envoy_path") == "stored" && !row.brokerBefore {
					answer.StoredPath, answer.PathProblem, answer.PathInstall, answer.ListDiffers = told.stored, told.problem, told.install, told.differs
					answer.StoredPathPlace, answer.OnlyPath = told.place, told.only
				}
				_ = json.NewEncoder(w).Encode(answer)
			}))
			t.Cleanup(broker.Close)
			rig := newRig(t, func(o *ciphertoken.Options) {
				o.BrokerURL, o.AsksStoredPath = broker.URL, row.asks
				if row.serves {
					o.ServesSession = func(*http.Request) bool { return true }
				}
			})
			for request := range 2 {
				decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				if err != nil {
					t.Fatalf("Verify %d: %v", request, err)
				}
				if got := (path{decided.StoredPath, decided.PathProblem, decided.PathInstall, decided.ListDiffers, decided.OnlyPath, decided.StoredPathPlace}); !reflect.DeepEqual(got, row.want) {
					t.Errorf("Verify %d answers the path %+v, want %+v", request, got, row.want)
				}
			}
			if live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); err != nil || live.StoredPath != row.want.stored {
				t.Errorf("LiveUntil = %+v, %v; want the path %q", live, err, row.want.stored)
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(forms, row.asked) {
				t.Errorf("the broker was sent %v, want %v: the first request's questions, whose answer every later request shares", forms, row.asked)
			}
		})
	}
}
