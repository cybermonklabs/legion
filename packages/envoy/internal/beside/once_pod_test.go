package beside

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const formerSession = "conversation-former"

func (p *pod) publishCI(t *testing.T, c ciCopy, key, holder string) string {
	t.Helper()
	payload := c.payload()
	status, answer := p.call(t, http.MethodPost, "/v1/messages/publish", listenerwire.PublishRequest{
		Topic: contracts.RoleTopicPrefix + legionsRole, Keep: new(false),
		MessageBody: listenerwire.MessageBody{SourceSession: c.sender, Message: c.text(), Payload: &payload, DedupeKey: key, Handoff: new(false)},
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	var sent listenerwire.PublishResponse
	require.NoError(t, json.Unmarshal(answer, &sent))
	require.Equal(t, holder, sent.Holder, "%s", answer)
	require.NotEmpty(t, sent.EventID, "%s", answer)
	return sent.EventID
}

func (p *pod) copiesOf(c ciCopy) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	copies := 0
	for _, id := range slices.Concat(p.conversation, p.waiting) {
		if strings.Contains(p.hub.texts[id], c.once()) {
			copies++
		}
	}
	return copies
}

func (p *pod) awaitCopies(t *testing.T, c ciCopy, want int) {
	t.Helper()
	testwait.Eventually(t, "the agent to have the notice", func() bool { return p.copiesOf(c) >= want })
}

func (p *pod) confirmedFor(t *testing.T, session string) {
	t.Helper()
	js, err := testnats.Connect(t, p.server.NATSURL()).JetStream()
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(session)
	require.True(t, ok)
	var last *nats.ConsumerInfo
	testwait.Eventually(t, "every message of "+session+" to be confirmed", func() bool {
		last, err = js.ConsumerInfo(bus.Stream, name)
		return err == nil && last.NumPending == 0 && last.NumAckPending == 0
	})
	require.NotZero(t, last.AckFloor.Stream, "the consumer never handed a message over, so an empty one says nothing")
}

func (p *pod) givenOnce(t *testing.T, c ciCopy, want int) {
	t.Helper()
	p.awaitEachGiven(t)
	p.save()
	p.confirmedFor(t, hubSession)
	require.Equal(t, want, p.copiesOf(c), "the agent has %d copies of the notice", p.copiesOf(c))
}

type handOver int

const (
	leftUnread handOver = iota
	leftRead
	leftNoRecord
)

func startFormer(t *testing.T, server *listenerservertest.Server, notice ciCopy, how handOver) *pod {
	t.Helper()
	former := newPodAt(t, server, server.URL, legionsRole, http.NotFoundHandler(), func(h *hub) {
		h.session = formerSession
		h.begin()
	})
	former.awaitRole(t, legionsRole)
	former.admits(how == leftRead)
	former.publishCI(t, notice, "task-ci:first", formerSession)
	if how == leftRead {
		former.awaitCopies(t, notice, 1)
		former.save()
		former.confirmedFor(t, formerSession)
	}
	former.killProgram(t)
	if how == leftNoRecord {
		require.NoError(t, server.ReleaseRole(legionsRole))
	} else {
		status, answer := former.call(t, http.MethodDelete, "/v1/interests/"+formerSession, nil)
		require.Equal(t, http.StatusNoContent, status, "%s", answer)
	}
	return former
}

func TestTheNextHolderIsGivenACINoticeOnce(t *testing.T) {
	t.Parallel()
	notice := ciFailure(onceHead, "build")
	for _, row := range []struct {
		name    string
		how     handOver
		kept    bool
		restart bool
	}{
		{"its predecessor did not read it", leftUnread, true, false},
		{"its predecessor did not read it, and the program starts again between the copies", leftUnread, true, true},
		{"its predecessor read it before the switch", leftRead, false, false},
		{"the role was freed without a record of the takeover", leftNoRecord, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := listenerservertest.Start(t)
			startFormer(t, server, notice, row.how)
			next := newPodAt(t, server, server.URL, legionsRole, http.NotFoundHandler(), (*hub).begin)
			next.awaitRole(t, legionsRole)
			if row.kept {
				next.awaitCopies(t, notice, 1)
				next.save()
				next.confirmedFor(t, hubSession)
			}
			if row.restart {
				next.killProgram(t)
				next.resumed = true
				next.startProgram(t)
				next.awaitRole(t, legionsRole)
			}
			next.publishCI(t, notice, "task-ci:successor", hubSession)
			next.givenOnce(t, notice, 1)
		})
	}
}

func TestALateCopyOfACINoticeIsNotGivenAgain(t *testing.T) {
	t.Parallel()
	notice := ciFailure(onceHead, "build")
	for _, row := range []struct {
		name  string
		later ciCopy
		want  int
	}{
		{"the same notice", notice, 1},
		{"another check", ciFailure(onceHead, "lint"), 2},
		{"another revision", ciFailure(otherHead, "build"), 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startLegionsPod(t)
			p.publishCI(t, notice, "task-ci:successor", hubSession)
			p.awaitCopies(t, notice, 1)
			p.save()
			p.publishCI(t, row.later, "task-ci:late", hubSession)
			p.awaitEachGiven(t)
			p.save()
			p.confirmedFor(t, hubSession)
			require.Equal(t, row.want, p.copiesOf(notice)+p.copiesOfOther(notice, row.later))
		})
	}
}

func (p *pod) copiesOfOther(notice, later ciCopy) int {
	if later.once() == notice.once() {
		return 0
	}
	return p.copiesOf(later)
}
