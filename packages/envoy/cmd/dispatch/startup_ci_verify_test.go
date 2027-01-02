//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDispatchAnswersTheListenersReadRequestInBothServingModes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		startsServing bool
	}{
		{"in a process that the first serving finds running", false},
		{"in a process that starts while the lane serves", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedCIReconcileHead(t, database)
			_, natsURL := testnats.Start(t)
			listener := makeCIStateBucket(t, natsURL)
			t.Cleanup(listener.StopWatch)
			github := startCIReconcileGitHub(t)
			_, pem := githubtest.Key(t)
			var leases bootLeases
			leases.jobs[jobCIVerify] = storetest.Leases(t, database.Pool)
			s := &startupState{
				database:      database,
				natsClient:    connectDispatchPublisher(t, natsURL, natsURL),
				appCfg:        &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
				ciRecordClock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
				runner:        jobRunner{roles: roles.All},
				leases:        leases,
				boot:          bootConfig{LeaseInterval: 100 * time.Millisecond, GitHubAPIBase: github.URL, VerdictAppID: ciReconcileVerdictApp},
				log:           &switchedLines{direct: os.Stderr},
			}

			bucket := ciStateBucket(t, natsURL)
			js, err := s.natsClient.Connection().JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			answersRead := func(mode string) {
				t.Helper()
				key := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
				if err := js.PurgeStream("KV_"+cievidence.BucketName, &natsgo.StreamPurgeRequest{Subject: "$KV." + cievidence.BucketName + "." + key}); err != nil {
					t.Fatalf("expire the head's record before the request in %s: %v", mode, err)
				}
				request := "read." + key
				if _, err := bucket.Create(request, fmt.Appendf(nil, `{"kind":"read","owner":%q,"repo":%q,"number":"7","sha":%q}`,
					ciReconcileOwner, ciReconcileName, ciReconcileHeadSHA)); err != nil {
					t.Fatalf("write the listener's read request in %s: %v", mode, err)
				}
				testwait.Until(t, "Dispatch to answer the listener's read request in "+mode, func() (string, bool) {
					_, err := bucket.Get(request)
					return fmt.Sprintf("read of the request: %v", err), errors.Is(err, natsgo.ErrKeyNotFound)
				})
				entry, err := bucket.Get(key)
				if err != nil {
					t.Fatalf("read the record of the head that was read in %s: %v", mode, err)
				}
				var state cirecord.State
				if err := json.Unmarshal(entry.Value(), &state); err != nil {
					t.Fatalf("decode the record of the head that was read in %s: %v", mode, err)
				}
				if build := state.Checks["build"]; build.CheckRunID != 11 || build.Conclusion != "success" {
					t.Errorf("the record after the read in %s holds build as %+v, want GitHub's run 11 with success", mode, build)
				}
			}

			if row.startsServing {
				cieventstest.ActivateLongAgo(t, database.Pool)
			}
			t.Cleanup(s.startCIVerify(t.Context()))
			if !row.startsServing {
				answersRead("no serving")
				cieventstest.ActivateLongAgo(t, database.Pool)
			}
			answersRead("event serving")
			if err := cievents.SetServing(t.Context(), database.Pool, 0, false); err != nil {
				t.Fatalf("end the serving: %v", err)
			}
			answersRead("no serving after the return")
		})
	}
}
