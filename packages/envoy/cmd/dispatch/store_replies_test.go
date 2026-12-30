package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryDeliveryAddressOfADispatchProcessNamesTheAccountOfItsStore(t *testing.T) {
	t.Parallel()
	const named = "_INBOX.notifications."
	for place, hub := range testnats.StorePlaces(named + ">") {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			stores, natsURL := hub(t)
			provisionMultiprocessStreams(t, stores)
			bustest.ProvisionURL(t, stores, 1)
			database := storetest.Open(t)
			seedDeliverySettings(t, database)
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "[]")
			}))
			t.Cleanup(github.Close)
			outside := testnats.Connect(t, stores)
			owner, err := envoybustest.Connect([]string{stores})
			if err != nil {
				t.Fatalf("connect where the stores are: %v", err)
			}
			t.Cleanup(owner.Close)
			if err := mergestate.Open(testwait.Context(t), owner, 1); err != nil {
				t.Fatalf("make the merge-state bucket: %v", err)
			}
			readers := []struct{ name, stream, create string }{
				{"the delivery intake", bus.Stream, "." + bus.DispatchDeliveryDurable},
				{"the job intake", bus.Stream, "." + bus.DispatchJobDurable},
				{"the Legion state intake", bus.Stream, "." + bus.DispatchLegionStateDurable},
				{"the watch of the CI records", "KV_" + bus.CIStateBucket, ""},
				{"the watch of the merge states", "KV_" + bus.MergeStateBucket, ""},
				{"the watch of the role claims", "KV_" + bus.RoleClaimBucket, ""},
				{"the list of the private projects", "KV_" + bus.PrivateProjectsBucket, ""},
			}
			follows, made := map[string]*testnats.ConsumerCreates{}, map[string][]testnats.ConsumerCreate{}
			for _, reader := range readers {
				if follows[reader.stream] == nil {
					follows[reader.stream] = testnats.FollowConsumerCreates(t, outside, reader.stream)
				}
			}
			startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
				NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: githubAppEnv(t, github.URL),
			}).waitHealthy(t)
			testwait.Until(t, "each push reader of Dispatch to have made its consumer", func() (string, bool) {
				for stream, follow := range follows {
					for _, create := range follow.Take(t) {
						if create.DeliverSubject != "" {
							made[stream] = append(made[stream], create)
						}
					}
				}
				var waiting []string
				for _, reader := range readers {
					found := false
					for _, create := range made[reader.stream] {
						found = found || strings.Contains(create.Subject, reader.create)
					}
					if !found {
						waiting = append(waiting, reader.name)
					}
				}
				return "waiting for " + strings.Join(waiting, ", "), len(waiting) == 0
			})
			for stream, creates := range made {
				for _, create := range creates {
					if token, under := strings.CutPrefix(create.DeliverSubject, named); !under || strings.Contains(token, ".") {
						t.Errorf("Dispatch asked at %s for the messages of %s at %q, want one token under %s", create.Subject, stream, create.DeliverSubject, named)
					}
				}
			}
			for _, follow := range follows {
				follow.AwaitHeard(t)
			}
		})
	}
}
