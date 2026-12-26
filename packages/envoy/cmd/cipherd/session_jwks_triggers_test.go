package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/googlesessionkeys"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachTriggerPublishes(t *testing.T) {
	t.Parallel()
	for _, trigger := range []struct {
		name string
		// receipts is how many the trigger alone must lead to: the refresh repeats, a reread does not.
		receipts int
		fire     func(t *testing.T, k *keySetReplica)
	}{
		{"the policy refresh", 2, func(t *testing.T, k *keySetReplica) {
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				k.sets.PublishEvery(t.Context(), k.rig.current, time.Millisecond)
			}()
			t.Cleanup(func() { <-stopped })
		}},
		{"a peer's reread", 1, func(t *testing.T, k *keySetReplica) {
			ran := false
			reread := k.sets.AfterReread(func(context.Context, string) error { ran = true; return nil }, t.Context(), k.rig.current)
			if err := reread(t.Context(), sessionSecret); err != nil || !ran {
				t.Fatalf("the wrapped reread ran %t and answered %v; want it run and its own nil", ran, err)
			}
		}},
		{"this pod's own reread", 1, func(t *testing.T, k *keySetReplica) {
			k.sets.AfterRereadHere(t.Context(), k.rig.current, sessionSecret)
		}},
	} {
		t.Run(trigger.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			rig.project(t, deploying(firstCommit, digestOne))
			replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

			trigger.fire(t, replica)
			testwait.Eventually(t, "the trigger's publications", func() bool { return len(replica.receipts()) >= trigger.receipts })

			if first := replica.receipts()[0]; first["outcome"] != "added" || first["revision"] != firstCommit {
				t.Fatalf("the first receipt is %v; want a version added under %s", first, firstCommit)
			}
			if n := rig.attempts(); n != 1 {
				t.Fatalf("%d adds were asked for; want one", n)
			}
		})
	}
}

func TestARereadThatChangesNoPublishedKeyPublishesNothing(t *testing.T) {
	t.Parallel()
	failed := errors.New("the reread failed")
	for _, row := range []struct {
		name string
		fire func(t *testing.T, k *keySetReplica)
	}{
		{"a peer's reread that failed", func(t *testing.T, k *keySetReplica) {
			reread := k.sets.AfterReread(func(context.Context, string) error { return failed }, t.Context(), k.rig.current)
			if err := reread(t.Context(), sessionSecret); !errors.Is(err, failed) {
				t.Fatalf("the wrapped reread answered %v; want its own failure", err)
			}
		}},
		{"a peer's reread of another secret", func(t *testing.T, k *keySetReplica) {
			reread := k.sets.AfterReread(func(context.Context, string) error { return nil }, t.Context(), k.rig.current)
			if err := reread(t.Context(), "another.secret"); err != nil {
				t.Fatal(err)
			}
		}},
		{"this pod's own reread of another secret", func(t *testing.T, k *keySetReplica) {
			k.sets.AfterRereadHere(t.Context(), k.rig.current, "another.secret")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			rig.project(t, deploying(firstCommit, digestOne))
			replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})
			logged := make(chan struct{})
			go func() {
				defer close(logged)
				for t.Context().Err() == nil && len(replica.logged.Records()) == 0 {
					testwait.Pause(time.Millisecond)
				}
			}()

			row.fire(t, replica)
			testwait.Quiet(t, "a publication", logged, 500*time.Millisecond, "a publication this must not start would run in a goroutine that nothing reports")
		})
	}
}

// A deployment that configures no destination has a nil sessionKeySets, and the broker wires every
// trigger to it all the same.
func TestTheTriggersDoNothingWithoutADestination(t *testing.T) {
	t.Parallel()
	var none *sessionKeySets
	none.PublishAll(t.Context(), nil)
	none.PublishEvery(t.Context(), nil, time.Millisecond)
	none.AfterRereadHere(t.Context(), nil, sessionSecret)
	own := errors.New("the reread's own answer")
	reread := none.AfterReread(func(context.Context, string) error { return own }, t.Context(), nil)
	if err := reread(t.Context(), sessionSecret); !errors.Is(err, own) {
		t.Fatalf("the reread answered %v; want its own answer", err)
	}
}

// TestADeploymentThatMovesUnderAPublicationIsNotCertified moves what the publication read: before
// its add, while it waits for the lock it claims under, and as the add is sent. The first two add
// and claim nothing. The last leaves a version that no receipt names until a later publication
// reads the deployment as it now is. A deployment that landed is no failure, and one that cannot
// be read or cannot sign is.
func TestADeploymentThatMovesUnderAPublicationIsNotCertified(t *testing.T) {
	t.Parallel()
	write := func(text string) func(*testing.T, *sessionKeySetRig) {
		return func(t *testing.T, r *sessionKeySetRig) {
			if err := os.WriteFile(r.file, []byte(text), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	for _, moved := range []struct {
		name string
		move func(*testing.T, *sessionKeySetRig)
		// says is the failure reported, empty where another deployment landed.
		says string
		// next is the commit a later publication certifies, where the deployment is whole again.
		next string
	}{
		{"its commit", write(deploying(secondCommit, digestOne)), "", secondCommit},
		{"its key set", write(deploying(firstCommit, digestBoth)), "", ""},
		{"its destination", write(deployingTo(firstCommit, otherDestination, digestOne)), "", ""},
		{"its file, which no longer parses", write(`{"commit":`), "document", ""},
		{"its file, which is gone", func(t *testing.T, r *sessionKeySetRig) {
			if err := os.Remove(r.file); err != nil {
				t.Error(err)
			}
		}, "BROKER_GOOGLE_SESSION_DEPLOYMENT", ""},
		{"the key the stored value signs with", func(_ *testing.T, r *sessionKeySetRig) {
			r.secrets.Put(policytest.TypeSecret(sessionSecret, policy.OwnerShared, policy.TierAgent,
				policy.TypeGoogleSession, sessionValue(signingKid, verifierTwo)))
		}, "stores the key version " + verifierTwo, ""},
	} {
		for _, point := range []struct {
			// during is the call the move comes before, empty where the writer has decided to add and
			// stands behind the claim's lock.
			name, during string
			adds         int
		}{
			{"before the add", "AccessSecretVersion", 0},
			{"while it waits for the lock", "", 0},
			{"as the add is sent", "AddSecretVersion", 1},
		} {
			t.Run(moved.name+" "+point.name, func(t *testing.T) {
				t.Parallel()
				rig := newSessionKeySetRig(t, verifierOne)
				rig.project(t, deploying(firstCommit, digestOne))
				replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})
				if point.during == "" {
					rig.publishBehindTheLock(t, func() { moved.move(t, rig) }, replica)
				} else {
					var once sync.Once
					rig.fake.BeforeCall = func(method string) {
						if method == point.during {
							once.Do(func() { moved.move(t, rig) })
						}
					}
					replica.publish(t)
				}

				refusals, failed := replica.refusals(t), seriesOf(replica.registry, unpublishedMetric)
				if moved.says == "" {
					if len(refusals) != 0 || len(failed) != 0 {
						t.Fatalf("the publication reported %v and exports %v; want no failure for a rollout", refusals, failed)
					}
				} else if len(refusals) != 1 || !strings.Contains(refusals[0].Error(), moved.says) || len(failed) != 1 {
					t.Fatalf("the publication reported %v and exports %v; want one failure saying %q", refusals, failed, moved.says)
				}
				if receipts, confirmed := replica.receipts(), replica.confirmed(); len(receipts) != 0 || len(confirmed) != 0 {
					t.Fatalf("the replica certified %v and exports %v; want neither", receipts, confirmed)
				}
				if n := rig.attempts(); n != point.adds {
					t.Fatalf("%d adds were asked for; want %d", n, point.adds)
				}
				if held := rig.row(t); held.Outstanding() != (point.adds != 0) {
					t.Fatalf("the publication row is %+v after %d adds; want an intent only where an add was sent", held, point.adds)
				}
				if moved.next == "" {
					return
				}
				replica.publish(t)
				if receipt := replica.receipt(t); receipt["revision"] != moved.next || receipt["version"] != "1" {
					t.Fatalf("the next publication certified %v; want version 1 under %s", receipt, moved.next)
				}
				if n := rig.attempts(); n != 1 {
					t.Fatalf("%d adds were asked for in all; want one", n)
				}
			})
		}
	}
}

// stalling is a secret store that answers no read of a stored value from the given one on.
type stalling struct {
	secretstore.Store
	from  int32
	reads atomic.Int32
}

func (s *stalling) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if s.reads.Add(1) >= s.from {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return s.Store.Read(ctx, source, opts)
}

// TestAnAttemptThatIsNotAnsweredEndsAndFreesTheClaim: the recheck reads the stored value while the
// claim's transaction holds the lock and a connection, so a store that stops answering must cost
// the other replicas no more than one attempt's timeout.
func TestAnAttemptThatIsNotAnsweredEndsAndFreesTheClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		from int32
	}{
		{"at its first read of the stored value", 1},
		{"at the recheck under the lock", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			rig.project(t, deploying(firstCommit, digestOne))
			pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
			replica, stored := rig.replica(t, "replica-a", pair), &stalling{Store: rig.secrets, from: row.from}
			replica.sets.secrets, replica.sets.publisher.Timeout = stored, 2*time.Second

			finished := make(chan struct{})
			go func() {
				defer close(finished)
				replica.publish(t)
			}()
			testwait.Eventually(t, "the attempt to end at its timeout", func() bool {
				select {
				case <-finished:
					return true
				default:
					return false
				}
			})

			if n := stored.reads.Load(); n != row.from {
				t.Fatalf("the attempt read the stored value %d times; want it stopped at read %d", n, row.from)
			}
			if refusals := replica.refusals(t); len(refusals) != 1 || !errors.Is(refusals[0], context.DeadlineExceeded) {
				t.Fatalf("the attempt reported %v; want its timeout", refusals)
			}
			if held := rig.row(t); held.Outstanding() || rig.attempts() != 0 {
				t.Fatalf("the publication row is %+v after %d adds; want nothing claimed and nothing added", held, rig.attempts())
			}
			next := rig.replica(t, "replica-b", pair)
			next.publish(t)
			if receipt := next.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "added" {
				t.Fatalf("the replica after it certified %v; want version 1 added", receipt)
			}
		})
	}
}
