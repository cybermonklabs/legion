//go:build unix

package envoybus_test

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func grantedFanoutUser(t *testing.T, grant natsgrant.Permissions) (string, testnats.GrantedUser) {
	t.Helper()
	seed, public := testnats.User(t)
	return seed, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

func followerOfSlice(slice int) native.FanoutFollower {
	return native.FanoutFollower{Session: fmt.Sprintf("ses_slice_%d", slice), Topics: []string{"notifications.example.>"}}
}

func followersOfSlices(slices ...int) []native.FanoutFollower {
	followers := make([]native.FanoutFollower, len(slices))
	for i, slice := range slices {
		followers[i] = followerOfSlice(slice)
	}
	return followers
}

func encodedFanoutAnswer(t *testing.T, answer native.FanoutAnswer) []byte {
	t.Helper()
	answer.V = native.FanoutQuestionVersion
	body, err := answer.Encode()
	require.NoError(t, err)
	return body
}

func answersOfSlices(t *testing.T, slices ...int) [][]byte {
	t.Helper()
	answers := make([][]byte, len(slices))
	for i, slice := range slices {
		answers[i] = encodedFanoutAnswer(t, native.FanoutAnswer{
			Slice: uint64(slice), LogID: "log-1", LogSeq: 7, Followers: []native.FanoutFollower{followerOfSlice(slice)},
		})
	}
	return answers
}

func TestTheQuestionWhoFollowsATopicEndsWithEachSliceOrAfterHalfASecond(t *testing.T) {
	t.Parallel()
	const topic, wholeTopic = "notifications.example.asked", "notifications.example.whole"
	whole := [2][][]byte{answersOfSlices(t, 0, 1, 2, 3), answersOfSlices(t, 4, 5, 6, 7)}
	for _, row := range []struct {
		name       string
		processes  [2][][]byte
		missing    string
		followers  []native.FanoutFollower
		incomplete bool
		refusal    string
	}{
		{
			name: "two processes with four slices each", processes: whole,
			followers: followersOfSlices(0, 1, 2, 3, 4, 5, 6, 7),
		},
		{
			name: "a process that stays silent", processes: [2][][]byte{whole[0], nil},
			missing: "[4 5 6 7]", followers: followersOfSlices(0, 1, 2, 3),
		},
		{
			name: "a process that refuses, and then answers what cannot be read",
			processes: [2][][]byte{whole[0], {
				encodedFanoutAnswer(t, native.FanoutAnswer{Refusal: &native.FanoutRefusal{Code: native.FanoutRefusedAnswerTooLarge, Reason: "too many followers"}}),
				[]byte("not json"),
			}},
			missing: "[4 5 6 7]", followers: followersOfSlices(0, 1, 2, 3), refusal: native.FanoutRefusedAnswerTooLarge,
		},
		{
			name: "a slice that answers twice", processes: [2][][]byte{whole[0], answersOfSlices(t, 3, 5, 6, 7)},
			missing: "[4]", followers: followersOfSlices(0, 1, 2, 3, 5, 6, 7),
		},
		{
			name: "a slice whose answer is incomplete", processes: [2][][]byte{whole[0], append(answersOfSlices(t, 4, 5, 6),
				encodedFanoutAnswer(t, native.FanoutAnswer{Slice: 7, LogID: "log-1", LogSeq: 7, Incomplete: []string{native.FanoutIncompleteListUnresolved}}))},
			followers: followersOfSlices(0, 1, 2, 3, 4, 5, 6), incomplete: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			askerSeed, asker := grantedFanoutUser(t, natsgrant.Dispatch(dispatchIdentity, natslayout.StoreAccountWords()))
			answererSeed, answerer := grantedFanoutUser(t, natsgrant.FanoutAnswer())
			hub := testnats.StartGranted(t, asker, answerer)
			heard := make(chan []byte, 4)
			for process, answers := range row.processes {
				conn, err := testnats.AwaitConnectSeed(t, hub.URL(), answererSeed)
				require.NoError(t, err)
				t.Cleanup(conn.Close)
				_, err = conn.Subscribe(natsgrant.FanoutAsk, func(question *nats.Msg) {
					given := answers
					if asked, err := native.DecodeFanoutQuestion(question.Data); err == nil && asked.Topic == wholeTopic {
						given = whole[process]
					}
					for _, answer := range given {
						_ = question.Respond(answer)
					}
					heard <- question.Data
				})
				require.NoError(t, err)
				require.NoError(t, conn.Flush())
			}
			requireHeard := func(topic string) {
				t.Helper()
				for range row.processes {
					asked, err := native.DecodeFanoutQuestion(testwait.Receive(t, "both processes to hear the question", heard))
					require.NoError(t, err)
					require.Equal(t, native.FanoutQuestion{V: 1, Requester: native.FanoutRequester{Sees: "all"}, Topic: topic}, asked)
				}
			}

			fake, logged := clocktest.New(time.Now()), &logtest.Recorder{}
			client, err := envoybus.ConnectDispatchFanout(t.Name(), []string{hub.URL()}, testnats.SeedOnly(askerSeed),
				bus.WithClock(fake), bus.WithLogger(slog.New(logged)))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			ctx, ends := testwait.Context(t), fake.Now().Add(500*time.Millisecond)
			type result struct {
				known envoybus.TopicFollowers
				err   error
			}
			results := make(chan result, 1)
			const label = "fanout_question"
			go pprof.Do(ctx, pprof.Labels(label, t.Name()), func(ctx context.Context) {
				known, err := client.Followers(ctx, topic)
				results <- result{known, err}
			})
			requireHeard(topic)
			if row.missing != "" {
				_, err := client.Followers(ctx, wholeTopic)
				require.NoError(t, err, "a later question's answers come behind the first one's, since NATS keeps the order of a connection")
				requireHeard(wholeTopic)
				testwait.Eventually(t, "the question to have read each answer and to wait for more", func() bool {
					asking := goroutinetest.Labelled(label, t.Name(), ".requestCoreOn(")
					return len(asking) == 1 && goroutinetest.ParkedAt(asking[0], "select", ".requestCoreOn(")
				})
				fake.AwaitArmedAt(t, "the question's end", ends)
				fake.Set(ends)
			}
			got := testwait.Receive(t, "the question to end", results)
			if row.missing == "" {
				require.NoError(t, got.err)
			} else {
				var unavailable *envoybus.ErrUnavailable
				require.ErrorAs(t, got.err, &unavailable)
				require.ErrorContains(t, got.err, row.missing)
			}
			require.ElementsMatch(t, row.followers, got.known.Followers)
			require.Equal(t, row.incomplete, got.known.Incomplete)
			var lines []string
			for _, record := range logged.Records() {
				if record.Level == slog.LevelError {
					record.Attrs(func(attr slog.Attr) bool {
						if attr.Key == "error" {
							lines = append(lines, attr.Value.String())
						}
						return true
					})
				}
			}
			if row.refusal == "" {
				require.Empty(t, lines)
			} else {
				require.Len(t, lines, 1)
				require.Contains(t, lines[0], row.refusal)
			}
		})
	}
}
