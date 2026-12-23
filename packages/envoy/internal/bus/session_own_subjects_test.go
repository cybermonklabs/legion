package bus

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A session's own subjects are its agent subject in either form and the four per-session forms,
// each under any project or repository, written for that session alone: no subject of the list
// overlaps another session's, and the consumer's reduction keeps each one as it is.
func TestSessionOwnSubjectsNamesTheAgentSubjectAndEachForm(t *testing.T) {
	t.Parallel()
	want := []string{
		"notifications.agent.ses_a",
		"notifications.agent.*.ses_a",
		"notifications.dispatch.agent.*.ses_a",
		"notifications.github._._.merge_state.ses_a.>",
		"notifications.envoy.brokerwake.ses_a",
		"notifications.envoy.notice.*.ses_a",
	}
	got := SessionOwnSubjects("ses_a")
	if !slices.Equal(got, want) {
		t.Fatalf("SessionOwnSubjects(ses_a) = %q, want %q", got, want)
	}
	reduced := slices.Clone(want)
	slices.Sort(reduced)
	if filters := SessionConsumerFilters(got); !slices.Equal(filters, reduced) {
		t.Errorf("the consumer filters of ses_a's own subjects = %q, want each as it is: %q", filters, reduced)
	}
	for _, subject := range got {
		for _, other := range SessionOwnSubjects("ses_b") {
			if SubjectsOverlap(subject, other) {
				t.Errorf("ses_a's own subject %s overlaps ses_b's %s", subject, other)
			}
		}
	}
}

// laneMessageID is the writer's message id a copy stored on subject carries where subject lies on
// the broker's lane or the notice lane, each with a fresh nonce, and "" for any other subject.
func laneMessageID(t *testing.T, subject string) string {
	t.Helper()
	var msgID string
	var err error
	switch {
	case strings.HasPrefix(subject, native.BrokerWakePrefix):
		msgID, err = native.BrokerWakeMessageID(id.New())
	case strings.HasPrefix(subject, native.NoticePrefix):
		msgID, err = native.NoticeKeptMessageID(id.New())
	}
	if err != nil {
		t.Fatalf("the writer's message id of a copy on %s: %v", subject, err)
	}
	return msgID
}

// storeOwnCopy stores body on subject through JetStream, under its writer's id where subject lies
// on an envoy lane (laneMessageID), and returns its stream sequence.
func storeOwnCopy(t *testing.T, owner *Client, subject, body string) uint64 {
	t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Data = []byte(body)
	if msgID := laneMessageID(t, subject); msgID != "" {
		msg.Header.Set(natsgo.MsgIdHdr, msgID)
	}
	ack, err := owner.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a copy on %s: %v", subject, err)
	}
	return ack.Sequence
}

// captureEnvoyLanes adds the broker's lane and the notice lane to the stream's subjects, as an
// operator's held update captures them.
func captureEnvoyLanes(t *testing.T, owner *Client) {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.Subjects = append(slices.Clone(config.Subjects), native.BrokerWakePrefix+">", native.NoticePrefix+">")
	if _, err := owner.JS().UpdateStream(&config); err != nil {
		t.Fatalf("capture the envoy lanes: %v", err)
	}
}

// A session's first consumer, made with no position, no resume record and no stopped row, starts at
// the first copy the stream holds on any of its own subjects, so a copy stored on one of its
// per-session forms before it registered, and before anything reached its agent subject, is
// delivered to it rather than passed over. It holds in both naming modes, each of which fixes the
// start by the same rule (create, freshFirst). The fresh mode starts a key with no record no later
// than the cutover boundary (consumernames.StoreState.Boundary), so its bucket's boundary lies past
// every sequence the row stores, leaving the start to that rule.
func TestASessionsFirstConsumerStartsAtTheFirstCopyOnAnyOwnSubject(t *testing.T) {
	t.Parallel()
	forms := []struct {
		name    string
		subject func(session string) (string, error)
	}{
		{"Dispatch's form", func(session string) (string, error) { return native.DispatchAgentSubject("INFRA", session) }},
		{"the merge-state form", func(session string) (string, error) { return native.MergeStateSubject("acme", "widgets", "7", session) }},
		{"the broker's lane", native.BrokerWakeSubject},
		{"the notice lane", func(session string) (string, error) { return native.NoticeSubject(contracts.NoProject, session) }},
	}
	for _, mode := range []struct {
		name      string
		consumers func(t *testing.T) (*Client, *SessionConsumers)
	}{
		{"the fixed mode", sessionConsumersOnStream},
		{"the fresh mode", func(t *testing.T) (*Client, *SessionConsumers) {
			owner, consumers, conn := freshSessionConsumersWithoutBucket(t)
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1 << 62}); err != nil {
				t.Fatalf("create the selection bucket: %v", err)
			}
			return owner, consumers
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := mode.consumers(t)
			captureEnvoyLanes(t, owner)
			ctx := testwait.Context(t)
			for i, form := range forms {
				session := "ses_first_own_copy_" + string(rune('a'+i))
				subject, err := form.subject(session)
				if err != nil {
					t.Fatalf("%s of %s: %v", form.name, session, err)
				}
				storeOwnCopy(t, owner, "notifications.github.o.r.push", "before the session")
				first := storeOwnCopy(t, owner, subject, "stored for the session before it registered")
				storeOwnCopy(t, owner, contracts.LegacyAgentSubject(session), "sent to its agent subject after it")
				var start SessionConsumerStart
				if err := madeAgainOnceBack(ctx, func() (err error) {
					start, err = consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
					return err
				}); err != nil {
					t.Fatalf("ensure the first consumer of %s: %v", session, err)
				}
				if !start.Created || start.StartSeq != first {
					t.Errorf("the first consumer of %s = %+v, want created at %d, the copy on %s (%s)", session, start, first, form.name, subject)
				}
			}
		})
	}
}
