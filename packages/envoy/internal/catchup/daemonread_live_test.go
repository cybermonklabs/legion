//go:build natslive

package catchup_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The two daemons of the daemon-read cases: the daemon of catchuptest.CopyProject and the daemon
// of otherProject, each by its project token.
const (
	infraToken = "infra"
	opsToken   = "ops"
)

// daemonCase is a daemon-read case: a rig whose store account holds the daemon users of infraToken
// and opsToken, one replica, which covers its rate slots so that daemon reads reach it, a
// connection of each daemon, and a context X of the rig session whose mailbox the daemons read.
type daemonCase struct {
	t       *testing.T
	r       *rig
	a       *replica
	daemons map[string]*natsgo.Conn
	x       string
}

func newDaemonCase(t *testing.T) *daemonCase {
	t.Helper()
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken, opsToken}})
	d := &daemonCase{t: t, r: r, a: r.start("a", 0, replicaConfig{}), daemons: map[string]*natsgo.Conn{}, x: newContext()}
	r.cover(d.a)
	for _, token := range []string{infraToken, opsToken} {
		d.daemons[token] = r.cluster.Connect(t, 2, r.cluster.Daemon(t, token))
	}
	return d
}

// copyOf stores in X's mailbox a direct copy of the rig session sent on origin, whose
// Envoy-Origin-Project is the project fan-out resolves for it.
func (d *daemonCase) copyOf(origin string) uint64 {
	d.t.Helper()
	return d.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: d.x, OriginSubject: origin, Data: []byte(`{"copy":"` + origin + `"}`)})
}

// sessionRead is the daemon read of X's mailbox after afterSeq of the mailbox stream identity, of
// at most max items, with no wait.
func (d *daemonCase) sessionRead(afterSeq, max uint64) listenerwire.CatchupDaemonReadRequest {
	return listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: d.x, StreamID: d.r.writer.MailboxIdentity(), AfterSeq: &afterSeq, Max: max}
}

// roleRead is the daemon read of the role mailbox of project's role from its start, of at most max
// items, with no wait.
func (d *daemonCase) roleRead(project, role string, max uint64) listenerwire.CatchupDaemonReadRequest {
	afterSeq := uint64(0)
	return listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), Project: project, Role: role, StreamID: d.r.writer.MailboxIdentity(), AfterSeq: &afterSeq, Max: max}
}

// read sends request as the trusted read of the daemon of token, and returns its answer.
func (d *daemonCase) read(token string, request listenerwire.CatchupDaemonReadRequest) listenerwire.CatchupDaemonReadAnswer {
	d.t.Helper()
	subject, err := native.DaemonReadSubject(token)
	if err != nil {
		d.t.Fatalf("the daemon's read subject: %v", err)
	}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		d.t.Fatalf("encode a daemon read: %v", err)
	}
	msg, err := d.daemons[token].RequestWithContext(testnats.Context(d.t), subject, body)
	if err != nil {
		d.t.Fatalf("send the daemon read of %s: %v", token, err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDaemonReadAnswer](msg.Data)
	if err != nil {
		d.t.Fatalf("the daemon read's answer %q does not decode: %v", msg.Data, err)
	}
	if answer.RequestID != request.RequestID {
		d.t.Fatalf("the daemon read %s was answered %q, for another request", request.RequestID, msg.Data)
	}
	return answer
}

// resultOfDaemonRead fails t unless answer holds a result, and returns it.
func resultOfDaemonRead(t *testing.T, what string, answer listenerwire.CatchupDaemonReadAnswer) listenerwire.CatchupDaemonReadResult {
	t.Helper()
	if answer.Result == nil {
		t.Fatalf("%s was answered %s, want a result", what, encoded(answer))
	}
	return *answer.Result
}

// A daemon's read of a session mailbox decides each copy by its Envoy-Origin-Project: the page
// holds the copies of the daemon's own project, and the answer counts as held back the copies of
// another project and of none and the mailbox's marker. Read a page of one at a time, the cursor
// passes each held-back item once, so every one is counted once. A role mailbox of the daemon's
// own project is read whole. The read writes no position and makes no consumer.
func TestADaemonReadReturnsOnlyItsProjectsCopiesAndCountsTheRest(t *testing.T) {
	d := newDaemonCase(t)
	infra := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	ops := contracts.AgentSubject(otherProject, rigSession)
	none := contracts.AgentSubject(contracts.NoProject, rigSession)
	infraFirst := d.copyOf(infra)
	opsFirst := d.copyOf(ops)
	d.copyOf(none)
	d.r.writer.Marker(rigSession, d.x, native.MarkerRebuildComplete, "", "")
	infraSecond := d.copyOf(infra)
	opsSecond := d.copyOf(ops)

	for _, c := range []struct {
		token string
		want  []uint64
	}{
		{infraToken, []uint64{infraFirst, infraSecond}},
		{opsToken, []uint64{opsFirst, opsSecond}},
	} {
		result := resultOfDaemonRead(t, "the "+c.token+" daemon's read", d.read(c.token, d.sessionRead(0, 100)))
		if got := seqsOf(result.Page); !slices.Equal(got, c.want) || result.HeldBack != 4 || result.Page.NextSeq != opsSecond {
			t.Errorf("the %s daemon's read of the session mailbox read %v, held back %d, with cursor %d; want its project's copies %v, the other 4 items held back and the cursor %d",
				c.token, got, result.HeldBack, result.Page.NextSeq, c.want, opsSecond)
		}
	}

	var read []uint64
	heldBack := uint64(0)
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 6 {
			t.Fatalf("the infra daemon's reads of one item took more pages than the mailbox's 6 items, reading %v", read)
		}
		result := resultOfDaemonRead(t, "a daemon read of one item", d.read(infraToken, d.sessionRead(cursor, 1)))
		if result.Page.NextSeq == cursor {
			break
		}
		read = append(read, seqsOf(result.Page)...)
		heldBack += result.HeldBack
		cursor = result.Page.NextSeq
	}
	if !slices.Equal(read, []uint64{infraFirst, infraSecond}) || heldBack != 4 {
		t.Errorf("the infra daemon's reads of one item read %v and held back %d in all, want %v and 4", read, heldBack, []uint64{infraFirst, infraSecond})
	}

	roleFirst := d.r.writer.RoleCopy(catchuptest.CopyProject, "lead", 0)
	roleSecond := d.r.writer.RoleCopy(catchuptest.CopyProject, "lead", roleFirst)
	result := resultOfDaemonRead(t, "the infra daemon's read of its role", d.read(infraToken, d.roleRead(catchuptest.CopyProject, "lead", 100)))
	if got := seqsOf(result.Page); !slices.Equal(got, []uint64{roleFirst, roleSecond}) || result.HeldBack != 0 {
		t.Errorf("the infra daemon's read of its project's role read %v and held back %d, want %v and none", got, result.HeldBack, []uint64{roleFirst, roleSecond})
	}

	for _, subject := range d.a.subjects(t) {
		if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.DURABLE.CREATE.") {
			t.Errorf("the replica sent the consumer create %s", subject)
		}
		if strings.HasPrefix(subject, "$KV."+native.PositionsBucket+".") {
			t.Errorf("the replica published %s, a write of a position", subject)
		}
	}
	if held := d.r.streamInfo("KV_" + native.PositionsBucket).State.Msgs; held != 0 {
		t.Errorf("%s holds %d keys after the daemon reads, want none", native.PositionsBucket, held)
	}
}

// A daemon reads only its own project's role mailboxes: its read of another project's role is
// refused other_project, while that project's daemon reads the role.
func TestADaemonReadOfAnotherProjectsRoleIsRefused(t *testing.T) {
	d := newDaemonCase(t)
	role := d.r.writer.RoleCopy(otherProject, "lead", 0)
	answer := d.read(infraToken, d.roleRead(otherProject, "lead", 100))
	if answer.Refusal == nil || *answer.Refusal != (listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalOtherProject}) {
		t.Errorf("the infra daemon's read of the role of %s was answered %s, want the refusal other_project alone", otherProject, encoded(answer))
	}
	result := resultOfDaemonRead(t, "the ops daemon's read of its role", d.read(opsToken, d.roleRead(otherProject, "lead", 100)))
	if got := seqsOf(result.Page); !slices.Equal(got, []uint64{role}) {
		t.Errorf("the ops daemon's read of its project's role read %v, want %d", got, role)
	}
}

// A copy of the daemon's agent-input family in a session mailbox goes only to the daemon of the
// copy's project: that daemon's read returns it, and another project's daemon's read holds it back
// and counts it.
func TestTheDaemonReadReturnsAFamilyCopyOnlyToItsProjectsDaemon(t *testing.T) {
	d := newDaemonCase(t)
	family, err := native.AgentInputSubject(infraToken, rigSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	input := d.copyOf(family)
	result := resultOfDaemonRead(t, "the infra daemon's read", d.read(infraToken, d.sessionRead(0, 100)))
	if got := seqsOf(result.Page); !slices.Equal(got, []uint64{input}) || result.HeldBack != 0 {
		t.Errorf("the infra daemon's read read %v and held back %d, want its family copy %d and none", got, result.HeldBack, input)
	}
	result = resultOfDaemonRead(t, "the ops daemon's read", d.read(opsToken, d.sessionRead(0, 100)))
	if got := seqsOf(result.Page); len(got) != 0 || result.HeldBack != 1 {
		t.Errorf("the ops daemon's read read %v and held back %d, want no copy and the infra family copy held back", got, result.HeldBack)
	}
}
