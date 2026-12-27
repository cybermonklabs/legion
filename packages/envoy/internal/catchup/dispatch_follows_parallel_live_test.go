//go:build natslive

package catchup_test

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFollowersReadDoesNotSerializeIndexReads(t *testing.T) {
	parallelFollowersReads(t, false)
}

func TestAFollowersReadDoesNotSerializeHeadReads(t *testing.T) {
	parallelFollowersReads(t, true)
}

func parallelFollowersReads(t *testing.T, heads bool) {
	t.Helper()
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	topic := followsForms[0] + ".>"
	subjects := map[string]bool{}
	for _, sid := range []string{"ses_parallel_a", "ses_parallel_b"} {
		cid := followsFixture(t, d.r, sid, topic)
		if heads {
			subjects[catchuptest.HeadKey(t, sid, cid)] = true
			continue
		}
		ckey, _ := native.ContextCkey(sid, cid)
		digest, _ := native.TopicDigest(topic)
		key, _ := listenerwire.CatchupFollowerIndexKey(digest, ckey)
		subjects["$KV."+native.ContextRecordsBucket+"."+key] = true
	}
	for _, unreadable := range []bool{false, true} {
		name := "readable"
		if unreadable {
			name = "unreadable before cursor"
		}
		t.Run(name, func(t *testing.T) {
			request := followsRequest(followsForms...)
			if unreadable {
				request.Cursor = "ses_parallel_z"
			}
			if heads && unreadable {
				var reads atomic.Int64
				defer answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if read.Stream != catchuptest.ContextRecordsStream || !subjects[read.Subject] {
						return leader()
					}
					reads.Add(1)
					return bus.SubjectMessage{}, bus.ErrNoMessage
				})()
				if page := followsPage(t, followers(t, d, request)); len(page.Followers) != 0 || page.Cursor != "" || reads.Load() != 0 {
					t.Errorf("the page after every follower read %d of their heads and named %+v, want no head read and no follower", reads.Load(), page)
				}
				return
			}
			ctx, cancel := context.WithTimeout(testnats.Context(t), 5*time.Second)
			defer cancel()
			release := make(chan struct{})
			var once sync.Once
			var mu sync.Mutex
			held := ""
			restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream != catchuptest.ContextRecordsStream || !subjects[read.Subject] {
					return leader()
				}
				mu.Lock()
				if held == "" {
					held = read.Subject
				}
				first := held == read.Subject
				mu.Unlock()
				if first {
					select {
					case <-release:
					case <-ctx.Done():
						return bus.SubjectMessage{}, ctx.Err()
					}
					if unreadable {
						return bus.SubjectMessage{}, bus.ErrNoMessage
					}
					return leader()
				}
				msg, err := leader()
				if err == nil {
					once.Do(func() { close(release) })
				}
				return msg, err
			})
			defer restore()
			beforeMisses := counter(t, d.a.service, readMissSample(catchup.ReadMissEnumeration, catchup.ReadMissPersisting))
			beforeKeyMisses := counter(t, d.a.service, readMissSample(catchup.ReadMissKey, catchup.ReadMissPersisting))
			answer := followers(t, d, request)
			select {
			case <-release:
			default:
				t.Fatal("the held candidate read timed out before an unrelated candidate completed")
			}
			if unreadable {
				followsUnavailable(t, answer)
				if got := counter(t, d.a.service, readMissSample(catchup.ReadMissEnumeration, catchup.ReadMissPersisting)); got != beforeMisses+1 {
					t.Fatalf("persisting %s misses = %d, want %d", catchup.ReadMissEnumeration, got, beforeMisses+1)
				}
				if got := counter(t, d.a.service, readMissSample(catchup.ReadMissKey, catchup.ReadMissPersisting)); got != beforeKeyMisses {
					t.Fatalf("index read changed persisting key misses from %d to %d", beforeKeyMisses, got)
				}
			} else {
				want := &listenerwire.CatchupDispatchFollowsPage{Followers: []listenerwire.CatchupDispatchFollower{
					{SessionID: "ses_parallel_a", Removable: true, Topics: []string{topic}},
					{SessionID: "ses_parallel_b", Removable: true, Topics: []string{topic}},
				}}
				if answer.Refusal != nil || !reflect.DeepEqual(answer.Result, want) {
					t.Fatalf("followers answered %s, want both followers in sid order: %+v", encoded(answer), want)
				}
			}
			if n := catchup.FollowsInFlightForTest(d.a.service); n != 0 {
				t.Errorf("%d topics are in flight once the followers read is answered, want none", n)
			}
		})
	}
}

func TestAFollowersReadRefusesASourceChangeAfterCandidateReads(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	topic := followsForms[0] + ".>"
	for _, sid := range []string{"ses_source_change_a", "ses_source_change_b"} {
		followsFixture(t, r, sid, topic)
	}
	bucketID, notificationsID := r.writer.ContextRecordsIdentity(), r.writer.NotificationsIdentity()
	var before uint64
	var reading, changed atomic.Bool
	var resolved atomic.Int64
	d := startDispatchCase(t, r, replicaConfig{hooks: catchup.Hooks{
		Classified: func(_ context.Context, sid, _ string, _ uint64, class catchup.Class) {
			if !reading.Load() || sid != "ses_source_change_a" && sid != "ses_source_change_b" {
				return
			}
			if class.Kind != catchup.ClassRegistered || class.Confirms() || resolved.Add(1) != 2 {
				return
			}
			catchuptest.AttachHeadSource(t, r.cluster, 2, before+1)
			changed.Store(true)
		},
	}})
	before = d.bucketLast()
	reading.Store(true)
	answer := followers(t, d, followsRequest(followsForms...))
	reading.Store(false)
	if !changed.Load() || resolved.Load() != 2 {
		t.Fatal("the source did not change after both candidates completed their reads")
	}
	if bucket, notifications := r.writer.ContextRecordsIdentity(), r.writer.NotificationsIdentity(); bucket != bucketID || notifications != notificationsID {
		t.Fatalf("source reattachment changed stream identities from %s/%s to %s/%s", bucketID, notificationsID, bucket, notifications)
	}
	followsUnavailable(t, answer)
	if after := d.bucketLast(); after != before {
		t.Fatalf("followers changed the context bucket from %d to %d", before, after)
	}
}
