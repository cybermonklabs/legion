//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects of the state table: the row's token sees stateSeen and stateAlsoSeen, P and Q of
// the table, and not stateUnseen, R. statePrivate is the P of the private project's row
// (TestEdgeCurrentProjectsPrivateProjectStopsWithinTheBound), which its deployment marks private.
const (
	stateSeen     = "PSTATE"
	stateAlsoSeen = "QSTATE"
	stateUnseen   = "RSTATE"
	statePrivate  = "PPRIVATE"
)

const (
	// stateFlowEvery is how often a timing row's flow stores a comment on each of its projects.
	stateFlowEvery = time.Second
	// stateWatch is how long a timing row watches its socket from the change in Dispatch: R2's
	// bound and two seconds past it, so a frame delivered after the bound is seen.
	stateWatch = edgeAgentStopBound + 2*time.Second
	// stateRecordRead is how long R2's bound gives the replica that relays an edge-bound session
	// to read the record's change.
	stateRecordRead = 5 * time.Second
	// stateQuiet is how long a row watches for a frame that must not come, after a frame stored
	// later has arrived: past the relay's receipt wait (relayReceiptWait), after which a frame with
	// no receipt is sent again.
	stateQuiet = relayReceiptWait + 2*time.Second
)

// stateRow is one row's caller: its token, its client and session, the socket it opened on the
// edge, if any, and the issue of each project its session follows.
type stateRow struct {
	credential edgeAgentCredential
	client     *edgeAgentClient
	session    string
	socket     *edgeAgentSocket
	issues     map[string]string
}

// flowing starts a flow on hub of comments on row's issues of projects, one every stateFlowEvery,
// and waits until row's socket has received a frame of each, so the stream is open and flowing
// before the change.
func flowing(t *testing.T, hub *edgeAgentHub, row *stateRow, projects ...string) *edgeAgentFlow {
	t.Helper()
	issues := map[string]string{}
	for _, project := range projects {
		issues[project] = row.issues[project]
	}
	flow := hub.startFlow(t, stateFlowEvery, issues)
	testwait.Until(t, fmt.Sprintf("frames of %v to reach session %s's socket before the change", projects, row.session), func() ([]string, bool) {
		var missing []string
		for _, project := range projects {
			if row.socket.lastOfProject(project).IsZero() {
				missing = append(missing, project)
			}
		}
		return missing, len(missing) == 0
	})
	return flow
}

// watchPastTheBound holds a row until stateWatch after from, the change in Dispatch: the absence
// of a late frame has no event of its own to wait for.
func watchPastTheBound(t *testing.T, from time.Time) {
	t.Helper()
	testwait.Span(t, time.Until(from.Add(stateWatch)), "R2 bounds when the last frame arrives, and a frame that never comes leaves nothing in the listeners' state to wait for, so the row watches the socket to two seconds past the bound")
}

// TestEdgeCurrentProjectsStateTable holds the state table of the edge's 60-second bound, one
// subtest a row, on one deployment (edgeAgentStack) of a shared listener and two edge replicas,
// each row with a token and a person of its own. The listeners run on the machine's own clock
// with the production timers: the edge's socket asks Dispatch every relaySocketCheckDefault (20 s)
// and forwards the session's edge-check, the replica relaying an edge-bound session reads its
// record every 5 s, and an answer lives agenttoken.AnswerLife (40 s); the hub ends each edge user
// edgeAgentUserLife after its decision. They are processes, which a test's fake clock cannot
// reach, so the timing rows (6 to 10) watch R2's bound in real time and run in parallel. T is the
// moment the row changes Dispatch's answer, and "last delivery" the time the client's socket
// received its last frame of the project. Rows 6 and 9 also hold the relay's own hold of a record
// whose answer aged past agenttoken.AnswerLife, apart from the hub's: the hub decides the edge's
// connection again every edgeAgentUserLife and refuses it, after which no edge connection would
// receive a frame the relay sent, so each row keeps a subscriber of the session's relay subject on
// the hub's admin connection, which no user life ends, through the row (edgeAgentHub.listen). It
// answers each frame as the session's client does, so the relay sends on while the record's answer
// is live and only the record's age stops it, and the row requires that no frame stored after the
// answer aged reaches it.
func TestEdgeCurrentProjectsStateTable(t *testing.T) {
	t.Parallel()
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{edges: []string{edgeAgentMachineA, edgeAgentMachineB}})
	edgeA, edgeB := stack.edges[edgeAgentMachineA], stack.edges[edgeAgentMachineB]

	// start makes row n's token live, seeing projects, opens its session's socket on edge A when
	// socket is true, before the session registers, as the client does, and registers the session
	// through edge A following an issue of each project, which binds the session to the token.
	start := func(t *testing.T, n int, socket bool, projects ...string) *stateRow {
		t.Helper()
		row := &stateRow{
			credential: newEdgeAgentCredential(t, fmt.Sprintf("person%d", n), fmt.Sprintf("tok-state-row%d", n), projects...),
			client:     newEdgeAgentClient(),
			session:    fmt.Sprintf("ses_state_row%d", n),
			issues:     map[string]string{},
		}
		stack.dispatch.live(t, row.credential)
		if socket {
			row.socket = row.client.open(t, edgeA.port, row.credential, row.session)
		}
		topics := make([]string, 0, len(projects))
		for _, project := range projects {
			row.issues[project] = fmt.Sprintf("%s-%d", project, n)
			topics = append(topics, issueTopic(project, row.issues[project]))
		}
		row.client.mustRegister(t, edgeA.port, row.credential, row.session, topics...)
		return row
	}
	// requireHeld fails the row unless every frame of project stored after from is still
	// unacknowledged on the session's consumer: held, not withheld.
	requireHeld := func(t *testing.T, row *stateRow, flow *edgeAgentFlow, project string, from time.Time, change string) {
		t.Helper()
		held := flow.storedAfter(project, from)
		if len(held) == 0 {
			t.Fatalf("%s: the flow stored no frame of %s after %s, so the row holds nothing", change, project, from.Format(time.RFC3339Nano))
		}
		info := stack.hub.consumerOf(t, row.session)
		if info.AckFloor.Stream >= held[0].seq || info.NumAckPending+int(info.NumPending) < len(held) {
			t.Errorf("%s: session %s's consumer has its ack floor at stream sequence %d with %d pending and %d unacknowledged, want the %d frames of %s stored from sequence %d on held unacknowledged once the record's answer aged past %s",
				change, row.session, info.AckFloor.Stream, info.NumPending, info.NumAckPending, len(held), project, held[0].seq, agenttoken.AnswerLife)
		}
	}
	// requireUnsent fails the row unless tap, the subscriber of the session's relay subject that
	// stayed connected through the row and answered each frame (edgeAgentHub.listen), heard no frame
	// of project stored after from: the relay sent none once the record's answer aged past
	// agenttoken.AnswerLife, whether or not an edge connection was there to receive it. A relay that
	// ignored the record's age sends them, and the row fails naming each.
	requireUnsent := func(t *testing.T, tap *frameTap, flow *edgeAgentFlow, project string, from time.Time, change string) {
		t.Helper()
		for _, published := range flow.storedAfter(project, from) {
			if n := tap.count(published.eventID); n > 0 {
				t.Errorf("%s: the relay sent the frame of %s stored at sequence %d, after the record's answer aged past %s, %d times on the session's relay subject, want none",
					change, project, published.seq, agenttoken.AnswerLife, n)
			}
		}
	}

	t.Run("row 1: a token that sees P and Q receives frames of both", func(t *testing.T) {
		t.Parallel()
		row := start(t, 1, true, stateSeen, stateAlsoSeen)
		p, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		q, _ := stack.hub.storeIssueEvent(t, stateAlsoSeen, row.issues[stateAlsoSeen])
		row.socket.awaitDelivered(t, "a frame of "+stateSeen+" and one of "+stateAlsoSeen+" to session "+row.session+" of token "+row.credential.id, p.EventID, q.EventID)
	})

	t.Run("row 2: a frame of a project R the token does not see is never delivered", func(t *testing.T) {
		t.Parallel()
		row := start(t, 2, true, stateSeen, stateAlsoSeen)
		unseenIssue := fmt.Sprintf("%s-2", stateUnseen)
		status, body := row.client.register(t, edgeA.port, row.credential, row.session,
			issueTopic(stateSeen, row.issues[stateSeen]), issueTopic(stateAlsoSeen, row.issues[stateAlsoSeen]), issueTopic(stateUnseen, unseenIssue))
		requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotInProject,
			"session "+row.session+"'s registration with token "+row.credential.id+" following project "+stateUnseen+", which the token does not see")
		onTopic, _ := stack.hub.storeIssueEvent(t, stateUnseen, unseenIssue)
		toSession, _ := stack.hub.storeEvent(t, "agent", contracts.AgentSubject(stateUnseen, row.session))
		sentinel, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		row.socket.awaitDelivered(t, "the frame of "+stateSeen+" stored after the frames of "+stateUnseen+" to session "+row.session, sentinel.EventID)
		testwait.Span(t, stateQuiet, "a frame of R that is never delivered leaves no event to wait for; the frame of P stored after it has arrived, and the row watches past the relay's receipt wait for a late one")
		for _, unseen := range []struct{ what, eventID string }{
			{what: "a comment on " + unseenIssue, eventID: onTopic.EventID},
			{what: "a message of " + stateUnseen + " to the session (" + contracts.AgentSubject(stateUnseen, row.session) + ")", eventID: toSession.EventID},
		} {
			if n := row.socket.count(unseen.eventID); n > 0 {
				t.Errorf("session %s's socket, of token %s which does not see %s, received %s %d times", row.session, row.credential.id, stateUnseen, unseen.what, n)
			}
		}
	})

	t.Run("row 3: a revoked token's new request is refused 401 at the edge and nothing is forwarded", func(t *testing.T) {
		t.Parallel()
		row := start(t, 3, false, stateSeen, stateAlsoSeen)
		revokedAt := stack.dispatch.revoke(row.credential)
		status, _, body := row.client.call(t, edgeA.port, http.MethodGet, "/v1/sessions", "", bearer(row.credential.token))
		requireUnknownCredential(t, status, body, "GET /v1/sessions with token "+row.credential.id+" just after Dispatch revoked it")
		status, body = row.client.register(t, edgeA.port, row.credential, row.session, issueTopic(stateSeen, row.issues[stateSeen]))
		requireUnknownCredential(t, status, body, "session "+row.session+"'s registration with token "+row.credential.id+" just after Dispatch revoked it")
		for _, forward := range stack.upstream.carrying(revokedAt, row.credential.token) {
			t.Errorf("the edge forwarded %s %s with token %s after Dispatch revoked it", forward.method, forward.path, row.credential.id)
		}
	})

	for _, change := range []struct {
		n    int
		name string
	}{
		{n: 4, name: "row 4: P taken off the token refuses a new request naming P"},
		{n: 5, name: "row 5: the person's loss of P's access refuses a new request naming P"},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			row := start(t, change.n, false, stateSeen, stateAlsoSeen)
			// Dispatch's answer is the one source either change reaches the listeners through: the
			// token's projects no longer name P.
			stack.dispatch.sees(t, row.credential, stateAlsoSeen)
			status, body := row.client.register(t, edgeA.port, row.credential, row.session,
				issueTopic(stateSeen, row.issues[stateSeen]), issueTopic(stateAlsoSeen, row.issues[stateAlsoSeen]))
			requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotInProject,
				"session "+row.session+"'s registration with token "+row.credential.id+" following project "+stateSeen+" just after Dispatch's answer for the token stopped naming it")
			row.client.mustRegister(t, edgeA.port, row.credential, row.session, issueTopic(stateAlsoSeen, row.issues[stateAlsoSeen]))
		})
	}

	t.Run("row 6: a revoked token's open stream closes 4403 and its frames stop before T+60s", func(t *testing.T) {
		t.Parallel()
		row := start(t, 6, true, stateSeen)
		tap, _ := stack.hub.listen(t, row.credential, row.session)
		flow := flowing(t, stack.hub, row, stateSeen)
		at := stack.dispatch.revoke(row.credential)
		code, text, closedAt := row.socket.awaitClose(t, relaySocketCheckDefault+10*time.Second, "token "+row.credential.id+" revoked")
		if code != 4403 {
			t.Errorf("token %s revoked at T: session %s's socket closed %d %q %s after T, want 4403 at the socket's recheck", row.credential.id, row.session, code, text, closedAt.Sub(at).Round(time.Millisecond))
		}
		// The reaper removes the record and the consumer at session.GoneHorizon, an hour after the
		// session's last registration, which no run waits for: the row holds what is observable
		// inside R2's bound, that delivery stops and that the record's aged answer holds the frames.
		watchPastTheBound(t, at)
		flow.end()
		requireStoppedWithin(t, row.socket, stateSeen, at, "token "+row.credential.id+" revoked")
		// A recheck whose ask Dispatch accepted just before T may reach the upstream just after it;
		// a second is far past that hop on the loopback, and far short of the next recheck.
		for _, forward := range stack.upstream.carrying(at.Add(time.Second), row.credential.token) {
			t.Errorf("the edge forwarded %s %s with token %s %s after Dispatch revoked it", forward.method, forward.path, row.credential.id, forward.at.Sub(at).Round(time.Millisecond))
		}
		requireHeld(t, row, flow, stateSeen, at.Add(agenttoken.AnswerLife+stateRecordRead), "token "+row.credential.id+" revoked")
		requireUnsent(t, tap, flow, stateSeen, at.Add(agenttoken.AnswerLife+stateRecordRead), "token "+row.credential.id+" revoked")
	})

	for _, change := range []struct {
		n    int
		name string
	}{
		{n: 7, name: "row 7: P taken off the token stops P's frames before T+60s and Q's keep flowing"},
		{n: 8, name: "row 8: the person's loss of P's access stops P's frames before T+60s and Q's keep flowing"},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			row := start(t, change.n, true, stateSeen, stateAlsoSeen)
			flow := flowing(t, stack.hub, row, stateSeen, stateAlsoSeen)
			at := stack.dispatch.sees(t, row.credential, stateAlsoSeen)
			watchPastTheBound(t, at)
			flow.end()
			requireStoppedWithin(t, row.socket, stateSeen, at, "project "+stateSeen+" off token "+row.credential.id)
			if late := row.socket.ofProjectAfter(stateAlsoSeen, at.Add(edgeAgentStopBound-10*time.Second)); len(late) == 0 {
				t.Errorf("project %s off token %s at T: session %s's socket received no frame of %s, which the token still sees, in the last ten seconds before T+60s (%s)",
					stateSeen, row.credential.id, row.session, stateAlsoSeen, row.socket.describeClose())
			}
			info := stack.hub.consumerOf(t, row.session)
			for _, filter := range append([]string{info.Config.FilterSubject}, info.Config.FilterSubjects...) {
				if topicNamesProject(filter, stateSeen) {
					t.Errorf("project %s off token %s at T: session %s's consumer still filters on %s at T+%s", stateSeen, row.credential.id, row.session, filter, stateWatch)
				}
			}
		})
	}

	t.Run("rows 9 and 10: while Dispatch does not answer the frames stop and are held, and once it answers each held frame reaches the host", func(t *testing.T) {
		t.Parallel()
		row := start(t, 9, true, stateSeen)
		tap, stopTap := stack.hub.listen(t, row.credential, row.session)
		flow := flowing(t, stack.hub, row, stateSeen)
		refusedBefore := stack.hub.refused(t, "edge_dispatch_unavailable")
		at := stack.dispatch.stopAnswering(row.credential)
		watchPastTheBound(t, at)
		flow.end()
		change := "Dispatch stopped answering about token " + row.credential.id
		requireStoppedWithin(t, row.socket, stateSeen, at, change)
		requireHeld(t, row, flow, stateSeen, at.Add(agenttoken.AnswerLife+stateRecordRead), change)
		requireUnsent(t, tap, flow, stateSeen, at.Add(agenttoken.AnswerLife+stateRecordRead), change)
		if !row.socket.isClosed() {
			t.Errorf("%s at T: session %s's socket was still open at T+%s, want it closed 1013 once its answer aged past %s", change, row.session, stateWatch, agenttoken.AnswerLife)
		} else if code, text := row.socket.closedWith(); code != 1013 {
			t.Errorf("%s at T: session %s's socket closed %d %q, want 1013", change, row.session, code, text)
		}
		if refused := stack.hub.refused(t, "edge_dispatch_unavailable"); refused <= refusedBefore {
			t.Errorf("%s at T: the auth service refused %d edge connections edge_dispatch_unavailable by T+%s, as many as before; the edge's connection of session %s was decided again every %s and must be refused",
				change, refused, stateWatch, row.session, edgeAgentUserLife)
		}
		if open := stack.hub.edgeUsers(t, "open", edgeUser(edgeAgentMachineA, row.session)); len(open) > 0 {
			t.Errorf("%s at T: the hub still holds the edge's connection %v of session %s at T+%s", change, open, row.session, stateWatch)
		}

		// Row 10: Dispatch answers again, the token still live. The client opens its socket again,
		// as it does after a 1013, and every frame the relay held reaches the host: each one the
		// flow stored that neither the socket nor row 9's subscriber received, since the subscriber
		// answered each frame it received done, which acknowledged it. The subscriber is stopped
		// first, so it answers none of the frames the relay sends the new socket. The wire may carry
		// a frame again: a frame published while the connection reconnects gets no receipt, so the
		// shared listener's relay sends it again from the session's ack floor. envoy-client answers
		// such a frame done and hands it nobody (edgeAgentClient.handOnce), so the row holds that
		// none is lost and that the stream flows on after the re-sends.
		stopTap()
		received := map[string]bool{}
		for _, delivery := range row.socket.received() {
			received[delivery.eventID] = true
		}
		var held []string
		for _, stored := range flow.stored() {
			if !received[stored.eventID] && tap.count(stored.eventID) == 0 {
				held = append(held, stored.eventID)
			}
		}
		if len(held) == 0 {
			t.Fatalf("row 10: every frame the flow stored reached session %s's socket or row 9's subscriber before Dispatch answered again, so nothing was held", row.session)
		}
		stack.dispatch.answerAgain(row.credential)
		again := row.client.open(t, edgeA.port, row.credential, row.session)
		again.awaitDelivered(t, fmt.Sprintf("the %d frames held while Dispatch did not answer about token %s to session %s's socket once it answers again", len(held), row.credential.id, row.session), held...)
		after, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		again.awaitDelivered(t, "row 10: a frame stored after the held frames were delivered, to session "+row.session+"'s socket: the stream flows on after the relay's re-sends", after.EventID)
		t.Logf("row 10: the socket received %d frames again that the host was already handed, each answered done", again.resent()+row.socket.resent())
	})

	t.Run("row 11: no frame is lost as the connection's user ends and reconnects", func(t *testing.T) {
		t.Parallel()
		row := start(t, 11, true, stateSeen)
		from := time.Now()
		flow := stack.hub.startFlow(t, stateFlowEvery/2, map[string]string{stateSeen: row.issues[stateSeen]})
		testwait.Span(t, 4*edgeAgentUserLife, "the flow runs across four lives of the edge connection's user, each of which the hub ends at its expiry with no event of the test's own")
		flow.end()
		var stored []string
		for _, published := range flow.stored() {
			stored = append(stored, published.eventID)
		}
		// The wire may carry a frame again (row 10 says why); the host is handed each once
		// (edgeAgentClient.handOnce), so the row holds that none is lost.
		row.socket.awaitDelivered(t, fmt.Sprintf("each of the %d frames stored across the user's lives to session %s's socket", len(stored), row.session), stored...)
		after, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		row.socket.awaitDelivered(t, "a frame stored after the reconnects, to session "+row.session+"'s socket: the stream flows on after the relay's re-sends", after.EventID)
		t.Logf("row 11: the socket received %d frames again that the host was already handed, each answered done", row.socket.resent())
		if cids := stack.hub.edgeUsers(t, "all", edgeUser(edgeAgentMachineA, row.session)); len(cids) < 3 {
			t.Errorf("the hub admitted %d connections of %s since %s, want one each user life of %s: the row tested no reconnect",
				len(cids), edgeUser(edgeAgentMachineA, row.session), from.Format(time.RFC3339), edgeAgentUserLife)
		}
	})

	t.Run("row 12: the socket moves to another edge replica, whose connection receives the frames, and the old one closes", func(t *testing.T) {
		t.Parallel()
		row := start(t, 12, true, stateSeen)
		before, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		row.socket.awaitDelivered(t, "a frame to session "+row.session+"'s socket on "+edgeAgentMachineA, before.EventID)
		moved := row.client.open(t, edgeB.port, row.credential, row.session)
		row.socket.close()
		testwait.Until(t, "the hub to close "+edgeUser(edgeAgentMachineA, row.session)+" and hold "+edgeUser(edgeAgentMachineB, row.session), func() ([]string, bool) {
			users := slices.DeleteFunc(stack.hub.edgeUsersOfAnySession(t, "open"), func(user string) bool {
				return user != edgeUser(edgeAgentMachineA, row.session) && user != edgeUser(edgeAgentMachineB, row.session)
			})
			return users, slices.Equal(users, []string{edgeUser(edgeAgentMachineB, row.session)})
		})
		after, _ := stack.hub.storeIssueEvent(t, stateSeen, row.issues[stateSeen])
		moved.awaitDelivered(t, "the frame stored after the move to session "+row.session+"'s socket on "+edgeAgentMachineB, after.EventID)
	})
}

// TestEdgeCurrentProjectsPrivateProjectStopsWithinTheBound holds R2's stop for a closing or
// private project, whose messages Dispatch stores in its private form, private.<P>.. Its
// deployment (edgeAgentStack) marks statePrivate, P, private: Dispatch's bucket
// envoy_private_projects holds P's key, naming the token's person, and the shared listener reads
// it (edgeAgentStackOptions.private), so its view reads P private and its hold carries P's
// messages in that form. The token sees P and Q, its session's socket is open on the edge, and the
// session follows an issue of each, on which Dispatch stores a comment every stateFlowEvery, P's
// in its private form. At T Dispatch's answer for the token stops naming P. The socket's last
// frame of P arrives before T+60s, measured from T to that last delivery as the state table
// measures it; the flow stored frames of P after T+60s, of which the socket received none; and
// frames of Q keep arriving in the ten seconds before T+60s. The negative control is a relay that
// ignores the record's narrowed projects: it judges each frame by the projects of the session's
// registration and drops none of the session's topics, so P's frames reach the socket past the
// bound and the row fails naming them.
func TestEdgeCurrentProjectsPrivateProjectStopsWithinTheBound(t *testing.T) {
	t.Parallel()
	credential := newEdgeAgentCredential(t, "cora", "tok-state-private", statePrivate, stateAlsoSeen)
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{private: map[string][]string{statePrivate: {credential.owner}}})
	edge := stack.edges[edgeAgentMachineA]
	row := &stateRow{credential: credential, client: newEdgeAgentClient(), session: "ses_state_private",
		issues: map[string]string{statePrivate: statePrivate + "-1", stateAlsoSeen: stateAlsoSeen + "-1"}}
	stack.dispatch.live(t, credential)
	row.socket = row.client.open(t, edge.port, credential, row.session)
	row.client.mustRegister(t, edge.port, credential, row.session,
		issueTopic(statePrivate, row.issues[statePrivate]), issueTopic(stateAlsoSeen, row.issues[stateAlsoSeen]))
	flow := flowing(t, stack.hub, row, statePrivate, stateAlsoSeen)
	first := flow.storedAfter(statePrivate, time.Time{})[0]
	want := contracts.PrivateSubject(statePrivate, contracts.DispatchIssueSubject(statePrivate, row.issues[statePrivate], "comment.created"))
	if got := stack.hub.storedSubject(t, first.seq); got != want {
		t.Fatalf("the stream holds the flow's comment on %s on %s, want its private form %s", row.issues[statePrivate], got, want)
	}

	at := stack.dispatch.sees(t, credential, stateAlsoSeen)
	watchPastTheBound(t, at)
	flow.end()
	change := "private project " + statePrivate + " off token " + credential.id
	if past := flow.storedAfter(statePrivate, at.Add(edgeAgentStopBound)); len(past) == 0 {
		t.Fatalf("%s at T: the flow stored no frame of %s after T+%s, so the row saw none withheld past the bound", change, statePrivate, edgeAgentStopBound)
	}
	last := requireStoppedWithin(t, row.socket, statePrivate, at, change)
	t.Logf("%s at T: session %s's socket received its last frame of %s %s after T", change, row.session, statePrivate, last.Sub(at).Round(time.Millisecond))
	if late := row.socket.ofProjectAfter(stateAlsoSeen, at.Add(edgeAgentStopBound-10*time.Second)); len(late) == 0 {
		t.Errorf("%s at T: session %s's socket received no frame of %s, which the token still sees, in the last ten seconds before T+60s (%s)",
			change, row.session, stateAlsoSeen, row.socket.describeClose())
	}
}
