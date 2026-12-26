//go:build natslive

package catchup_test

import (
	"errors"
	"maps"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFollowersHeadPayloadReusePreservesReadEvidence(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	const sid = "ses_payload_reuse"
	topic := followsForms[0] + ".>"
	cid := followsFixture(t, d.r, sid, topic)
	key := catchuptest.HeadKey(t, sid, cid)
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name        string
		stream      string
		subject     string
		read        int64
		change      func(*bus.SubjectMessage)
		unavailable bool
		empty       bool
		noProgress  bool
	}{
		{
			name: "identical bodies with distinct stored times", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) { msg.Time = msg.Time.Add(time.Second) },
		},
		{
			name: "unsourced corrupt records grant no authority", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				msg.Header = maps.Clone(msg.Header)
				delete(msg.Header, "Nats-Stream-Source")
				msg.Data = []byte("broken")
			},
		},
		{
			name: "identical bodies still need source authority", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				msg.Header = maps.Clone(msg.Header)
				delete(msg.Header, "Nats-Stream-Source")
			}, unavailable: true, noProgress: true,
		},
		{
			name: "identical bodies still need the source revision", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				fields := strings.Fields(msg.Header["Nats-Stream-Source"][0])
				fields[1] = "1"
				msg.Header = maps.Clone(msg.Header)
				msg.Header["Nats-Stream-Source"] = []string{strings.Join(fields, " ")}
			}, unavailable: true, noProgress: true,
		},
		{
			name: "identical bodies still need the configured source prefix", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				_, rest, _ := strings.Cut(msg.Header["Nats-Stream-Source"][0], " ")
				msg.Header = maps.Clone(msg.Header)
				msg.Header["Nats-Stream-Source"] = []string{catchuptest.ContextRecordsStream + ":" + contextstate.SourceHash("JS.other.API") + " " + rest}
			}, unavailable: true, noProgress: true,
		},
		{
			name: "identical bodies still need a current source epoch", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				_, rest, _ := strings.Cut(msg.Header["Nats-Stream-Source"][0], " ")
				msg.Header = maps.Clone(msg.Header)
				msg.Header["Nats-Stream-Source"] = []string{catchuptest.ContextRecordsStream + ":C=" + contextstate.SourceHash("envoy_context_heads_999") + " " + rest}
			}, unavailable: true, noProgress: true,
		},
		{
			name: "sourced markers are not head values", stream: bus.Stream, subject: subject,
			change: func(msg *bus.SubjectMessage) {
				msg.Header = maps.Clone(msg.Header)
				msg.Header["KV-Operation"] = []string{"DEL"}
				msg.Data = []byte("broken")
			},
		},
		{
			name: "terminal revision still comes from its read", stream: catchuptest.ContextRecordsStream, subject: key, read: 2,
			change: func(msg *bus.SubjectMessage) { msg.Sequence++ }, unavailable: true,
		},
		{
			name: "creation records still exclude a candidate", stream: catchuptest.ContextRecordsStream, subject: key, read: 1,
			change: func(msg *bus.SubjectMessage) { msg.Data = []byte(`{"v":2,"create":true}`) }, empty: true,
		},
		{
			name: "head key markers bypass payload decoding", stream: catchuptest.ContextRecordsStream, subject: key, read: 1,
			change: func(msg *bus.SubjectMessage) {
				msg.Header = maps.Clone(msg.Header)
				msg.Header["KV-Operation"] = []string{"PURGE"}
				msg.Data = []byte("broken")
			}, empty: true,
		},
		{
			name: "landing refuses changed bytes at the same revision", stream: bus.Stream, subject: subject, read: 1,
			change: unknownHeadField, unavailable: true,
		},
		{
			name: "terminal read refuses changed bytes at the same revision", stream: catchuptest.ContextRecordsStream, subject: key, read: 2,
			change: unknownHeadField, unavailable: true,
		},
		{
			name: "terminal read refuses malformed bytes at the same revision", stream: catchuptest.ContextRecordsStream, subject: key, read: 2,
			change: func(msg *bus.SubjectMessage) { msg.Data = []byte("{") }, unavailable: true,
		},
		{
			name: "a later request strictly decodes its first head", stream: catchuptest.ContextRecordsStream, subject: key, read: 1,
			change: unknownHeadField, unavailable: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var reads atomic.Int64
			testwait.Until(t, "the previous followers read to release its topic", func() (int, bool) {
				n := catchup.FollowsInFlightForTest(d.a.service)
				return n, n == 0
			})
			var changed atomic.Bool
			restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if row.noProgress && read.Stream == bus.Stream && read.Subject == native.ContextPrefix+">" {
					return bus.SubjectMessage{}, errors.New("source progress is unreadable")
				}
				msg, err := leader()
				if err == nil && read.Stream == row.stream && read.Subject == row.subject && read.Seq == 0 {
					n := reads.Add(1)
					if row.read == 0 || row.read == n {
						row.change(&msg)
						changed.Store(true)
					}
				}
				return msg, err
			})
			defer restore()
			before := d.bucketLast()
			answer := followers(t, d, followsRequest(followsForms...))
			if !changed.Load() {
				t.Fatal("the followers read did not reach the controlled storage answer")
			}
			if row.unavailable {
				followsUnavailable(t, answer)
			} else {
				want := &listenerwire.CatchupDispatchFollowsPage{Followers: []listenerwire.CatchupDispatchFollower{{SessionID: sid, Removable: true, Topics: []string{topic}}}}
				if row.empty {
					want.Followers = []listenerwire.CatchupDispatchFollower{}
				}
				if answer.Refusal != nil || !reflect.DeepEqual(answer.Result, want) {
					t.Fatalf("followers answered %s, want the confirmed follower: %+v", encoded(answer), want)
				}
			}
			if after := d.bucketLast(); after != before {
				t.Fatalf("followers changed the context bucket from %d to %d", before, after)
			}
		})
	}
	t.Run("terminal source epoch changes under unchanged stream identities", func(t *testing.T) {
		testwait.Until(t, "the previous followers read to release its topic", func() (int, bool) {
			n := catchup.FollowsInFlightForTest(d.a.service)
			return n, n == 0
		})
		bucketID, notificationsID := d.r.writer.ContextRecordsIdentity(), d.r.writer.NotificationsIdentity()
		before := d.bucketLast()
		var changed atomic.Bool
		restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if err == nil && read.Stream == bus.Stream && read.Subject == subject && read.Seq == 0 && changed.CompareAndSwap(false, true) {
				catchuptest.AttachHeadSource(t, d.r.cluster, 2, before+1)
			}
			return msg, err
		})
		defer restore()
		answer := followers(t, d, followsRequest(followsForms...))
		restore()
		if !changed.Load() {
			t.Fatal("the followers read did not reach the controlled landing read")
		}
		if bucket, notifications := d.r.writer.ContextRecordsIdentity(), d.r.writer.NotificationsIdentity(); bucket != bucketID || notifications != notificationsID {
			t.Fatalf("source reattachment changed stream identities from %s/%s to %s/%s", bucketID, notificationsID, bucket, notifications)
		}
		followsUnavailable(t, answer)
		testwait.Until(t, "the previous followers read to release its topic", func() (int, bool) {
			n := catchup.FollowsInFlightForTest(d.a.service)
			return n, n == 0
		})
		fresh := followers(t, d, followsRequest(followsForms...))
		want := &listenerwire.CatchupDispatchFollowsPage{Followers: []listenerwire.CatchupDispatchFollower{{SessionID: sid, Removable: true, Topics: []string{topic}}}}
		if fresh.Refusal != nil || !reflect.DeepEqual(fresh.Result, want) {
			t.Fatalf("followers under the new source epoch answered %s, want %+v", encoded(fresh), want)
		}
		if after := d.bucketLast(); after != before {
			t.Fatalf("followers changed the context bucket from %d to %d", before, after)
		}
	})
}

func unknownHeadField(msg *bus.SubjectMessage) {
	msg.Data = append([]byte(`{"decode_reuse_unknown":true,`), msg.Data[1:]...)
}
