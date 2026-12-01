package sandbox

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// checkingLauncher is a fake launcher of one slot whose hello says it waits for a start's
// credential and, where it checks, answers a check of its slot's gh files: from hosts, the token its
// hosts.yml holds now, which the test changes as the kubelet's projection would. It records each
// frame it was sent. A scripted one (connectScripted) answers no check itself: it hands each to
// asked, and the case writes the answer it chooses, when it chooses (answer).
type checkingLauncher struct {
	hosts  atomic.Value
	mu     sync.Mutex
	sent   []shimwire.Frame
	asked  chan shimwire.LauncherCredentialCheck
	writer *shimwire.Writer
	// conn is the launcher's end of its connection, which a case closes as a pod's replacement
	// closes its launchers'.
	conn net.Conn
}

// connectChecking connects a checkingLauncher of token's slot from its issue's pod in place of the
// rig's launcher, holding hosts, and waits until the runtime holds the connection ready.
func connectChecking(t *testing.T, g *rig, token claim.Token, checks bool, hosts string) *checkingLauncher {
	t.Helper()
	l := &checkingLauncher{}
	l.hosts.Store(hosts)
	return l.connect(t, g, token, checks)
}

// connectScripted connects a scripted checkingLauncher of token's slot, whose hello says it
// answers a check, and waits until the runtime holds the connection ready.
func connectScripted(t *testing.T, g *rig, token claim.Token) *checkingLauncher {
	t.Helper()
	l := &checkingLauncher{asked: make(chan shimwire.LauncherCredentialCheck, 4)}
	return l.connect(t, g, token, true)
}

// connect serves l as the launcher of token's slot from its issue's pod, its hello saying whether
// it answers a check (checks), and waits until the runtime holds the connection ready.
func (l *checkingLauncher) connect(t *testing.T, g *rig, token claim.Token, checks bool) *checkingLauncher {
	t.Helper()
	server, client := net.Pipe()
	pod := g.pod(SandboxName(token))
	session := g.r.launchers.accept(token, launcherIssue(token), g.keptSince(token), shimwire.LauncherHello{
		LauncherID: "checking-" + string(token), PodUID: string(pod.UID), CredentialWait: true, CredentialCheck: checks,
	})
	t.Cleanup(func() { _ = client.Close() })
	l.writer, l.conn = shimwire.NewWriter(client), client
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	go func() {
		_ = l.writer.WriteFrame(shimwire.LauncherState{})
		reader := bufio.NewReader(client)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			l.mu.Lock()
			l.sent = append(l.sent, frame)
			l.mu.Unlock()
			check, ok := frame.(shimwire.LauncherCredentialCheck)
			switch {
			case !ok:
			case l.asked != nil:
				l.asked <- check
			default:
				sum := sha256.Sum256([]byte(l.hosts.Load().(string)))
				_ = l.writer.WriteFrame(shimwire.LauncherCredentialCheckResult{ID: check.ID, OK: hex.EncodeToString(sum[:]) == check.TokenDigest})
			}
		}
	}()
	testwait.Eventually(t, "the checking launcher of "+string(token)+" is ready", func() bool {
		_, ready := g.r.launchers.state(token, string(pod.UID))
		return ready
	})
	return l
}

// answer writes frame on the scripted launcher's connection, as its answer to a check.
func (l *checkingLauncher) answer(t *testing.T, frame shimwire.Frame) {
	t.Helper()
	if err := l.writer.WriteFrame(frame); err != nil {
		t.Fatalf("the scripted launcher's answer %+v: %v", frame, err)
	}
}

// checks is every credential check the launcher was sent.
func (l *checkingLauncher) checks() []shimwire.LauncherCredentialCheck {
	l.mu.Lock()
	defer l.mu.Unlock()
	var checks []shimwire.LauncherCredentialCheck
	for _, frame := range l.sent {
		if check, ok := frame.(shimwire.LauncherCredentialCheck); ok {
			checks = append(checks, check)
		}
	}
	return checks
}

// slotToken is the token the hosts.yml of the default owner of slot's Secret in the pod of
// sandbox holds.
func slotToken(t *testing.T, g *rig, sandbox string, slot claim.Role) string {
	t.Helper()
	secret := g.secret(roleSecretName(sandbox, slot))
	if secret == nil {
		t.Fatalf("the Sandbox %s has no Secret of the slot %s", sandbox, slot)
	}
	token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(string(secret.Data[GitHubDefaultKey]))])
	if err != nil {
		t.Fatalf("the %s Secret's hosts.yml: %v", slot, err)
	}
	return token
}

// actingOwner gives the rig's runtime an ActsAs that answers, for the rig's root architect, the role
// acting holds ("" for none: its owner does no step).
func actingOwner(acting *atomic.Value) rigOption {
	acting.Store(claim.Role(""))
	return withOptions(func(o *Options) {
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			if role := acting.Load().(claim.Role); token == rootToken && role != "" {
				return role, true, nil
			}
			return "", false, nil
		}
	})
}

// storeOwner stores the rig's root architect's claim, as the supervisor stores it, so a write of
// its slot judges the role of the claim in it (judgeSlot).
func storeOwner(g *rig) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleArchitect})
}

// A runtime writes the architect's slot for the App of the step its owner does, and says when the
// slot's gh files hold it: while the runtime's ActsAs gives the architect the implementer,
// WriteSlotCredential writes the implement App's token into the slot's Secret; while the slot's
// launcher reads the review App's token in its hosts.yml, SlotHoldsCredential answers a wait,
// having asked the launcher once for the default owner's hosts.yml and the digest of the implement
// App's token; once the launcher reads the implement App's, it answers nil.
//
// The read takes each answer by the id of its check alone, whatever order the launcher answers in:
// an answer that carries Error and an answer of another frame type are failures of the read, which
// is no wait; an answer whose OK is false is a wait (runtime.ErrSlotCredentialPending); and where
// the launcher answers two checks in the reverse order, each read takes the answer of its own check.
//
// Once ActsAs gives the architect no other role, as when its step ended and no other act of the
// owner's runs, the write puts the review App's back. A launcher whose hello says it answers no
// check is sent none: the write still happens, and the answer is runtime.ErrAwaitsPodUpdate, which
// the pod's update round ends, the round the daemon opens for the act that waits on it
// (runtime.DriftCredentialCheck).
func TestASlotSaysWhenItsFilesHoldTheCredential(t *testing.T) {
	t.Parallel()
	var acting atomic.Value
	g := newRig(t, nil, actingOwner(&acting))
	g.spawn(rootSpec(t))
	storeOwner(g)
	sandbox := SandboxName(rootToken)
	implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)
	launcher := connectChecking(t, g, rootToken, true, review)

	acting.Store(claim.RoleImplementer)
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatalf("WriteSlotCredential(the architect) while it does the implementer step = %v", err)
	}
	if got := slotToken(t, g, sandbox, claim.RoleArchitect); got != implement {
		t.Fatalf("the architect's Secret holds %q after the write, want %q", got, implement)
	}

	err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer)
	if !errors.Is(err, runtime.ErrSlotCredentialPending) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("SlotHoldsCredential while the slot's hosts.yml holds the review App's token = %v, want a wait that is runtime.ErrSlotCredentialPending", err)
	}
	sum := sha256.Sum256([]byte(implement))
	checks := launcher.checks()
	if len(checks) != 1 || checks[0].HostsFile != "sjawhar/"+ghconfig.HostsFile || checks[0].TokenDigest != hex.EncodeToString(sum[:]) {
		t.Fatalf("the launcher was sent the checks %+v, want one of sjawhar/hosts.yml and the digest of %q", checks, implement)
	}

	launcher.hosts.Store(implement)
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer); err != nil {
		t.Fatalf("SlotHoldsCredential once the slot's hosts.yml holds the implement App's token = %v, want nil", err)
	}

	scripted := connectScripted(t, g, rootToken)
	read := func() <-chan error {
		done := make(chan error, 1)
		go func() { done <- g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer) }()
		return done
	}
	failed := func(err error) bool {
		return err != nil && !errors.Is(err, wait.ErrWaiting) && !errors.Is(err, runtime.ErrAwaitsPodUpdate)
	}
	pending := func(err error) bool { return errors.Is(err, runtime.ErrSlotCredentialPending) }
	for _, tc := range []struct {
		name   string
		answer func(shimwire.LauncherCredentialCheck) shimwire.Frame
		holds  func(error) bool
		want   string
	}{
		{"an answer with Error", func(check shimwire.LauncherCredentialCheck) shimwire.Frame {
			return shimwire.LauncherCredentialCheckResult{ID: check.ID, Error: "the gh file is not under the slot's gh directory"}
		}, failed, "a failure of the read, which is no wait"},
		{"an answer of another frame type", func(check shimwire.LauncherCredentialCheck) shimwire.Frame {
			return shimwire.LauncherStopResult{ID: check.ID, OK: true}
		}, failed, "a failure of the read, which is no wait"},
		{"an answer whose OK is false", func(check shimwire.LauncherCredentialCheck) shimwire.Frame {
			return shimwire.LauncherCredentialCheckResult{ID: check.ID}
		}, pending, "runtime.ErrSlotCredentialPending"},
	} {
		done := read()
		scripted.answer(t, tc.answer(testwait.Receive(t, "the check the read of "+tc.name+" sends", scripted.asked)))
		if err := testwait.Receive(t, "the read of "+tc.name, done); !tc.holds(err) {
			t.Errorf("SlotHoldsCredential of %s = %v, want %s", tc.name, err, tc.want)
		}
	}
	first := read()
	one := testwait.Receive(t, "the first of two checks", scripted.asked)
	second := read()
	two := testwait.Receive(t, "the second of two checks", scripted.asked)
	scripted.answer(t, shimwire.LauncherCredentialCheckResult{ID: two.ID, OK: true})
	scripted.answer(t, shimwire.LauncherCredentialCheckResult{ID: one.ID})
	if err := testwait.Receive(t, "the first read", first); !pending(err) {
		t.Errorf("the first read, whose check the launcher answered last with OK false, = %v, want runtime.ErrSlotCredentialPending", err)
	}
	if err := testwait.Receive(t, "the second read", second); err != nil {
		t.Errorf("the second read, whose check the launcher answered first with OK true, = %v, want nil", err)
	}

	before := connectChecking(t, g, rootToken, false, implement)
	acting.Store(claim.Role(""))
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatalf("WriteSlotCredential(the architect) once its step ended = %v", err)
	}
	if got := slotToken(t, g, sandbox, claim.RoleArchitect); got != review {
		t.Fatalf("the architect's Secret holds %q after the write to a launcher that answers no check, want %q", got, review)
	}
	err = g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.Contains(err.Error(), string(rootToken)) {
		t.Fatalf("SlotHoldsCredential of a launcher that answers no check = %v, want runtime.ErrAwaitsPodUpdate naming %s", err, rootToken)
	}
	if checks := before.checks(); len(checks) != 0 {
		t.Fatalf("a launcher that answers no check was sent %+v", checks)
	}
}

// A slot's launcher whose hello does not say it answers a credential check
// (shimwire.LauncherHello.CredentialCheck), a launcher of an image before the check, is sent no
// check, since it would end its connection on a frame it does not know: SlotHoldsCredential
// answers runtime.ErrAwaitsPodUpdate, and SlotChecksCredential names the pod, whose update round
// the act waiting on it opens (runtime.DriftCredentialCheck). A launcher whose hello names it is
// sent the check, and its answer is the read's; SlotChecksCredential names no pod for it.
//
// The control: credentialChecker that answers that a check is possible whatever the hello said
// sends the first launcher a check.
func TestASlotOfALauncherThatCannotCheckAwaitsThePodsUpdate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		checks bool
	}{
		{name: "a launcher whose hello names no credential check"},
		{name: "a launcher whose hello names the credential check", checks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var acting atomic.Value
			g := newRig(t, nil, actingOwner(&acting))
			g.spawn(rootSpec(t))
			storeOwner(g)
			launcher := connectChecking(t, g, rootToken, tc.checks, staticCredentialToken(claim.RoleArchitect))
			err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect)
			checks := launcher.checks()
			pod, checking, checkErr := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect))
			if checkErr != nil {
				t.Fatalf("SlotChecksCredential of the architect's slot = %v", checkErr)
			}
			if !tc.checks {
				if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || len(checks) != 0 {
					t.Fatalf("SlotHoldsCredential through a launcher that answers no check = %v, sending the checks %+v; want runtime.ErrAwaitsPodUpdate and no check",
						err, checks)
				}
				if want := string(g.pod(SandboxName(rootToken)).UID); checking || pod != want {
					t.Fatalf("SlotChecksCredential of a launcher that answers no check = %q, %t; want the pod %q and false", pod, checking, want)
				}
				return
			}
			if err != nil || len(checks) != 1 {
				t.Fatalf("SlotHoldsCredential through a launcher that answers a check = %v, sending the checks %+v; want nil after one check", err, checks)
			}
			if !checking || pod != "" {
				t.Fatalf("SlotChecksCredential of a launcher that answers a check = %q, %t; want no pod and true", pod, checking)
			}
		})
	}
}

// A check that reaches no answer is the wait for the slot's files (runtime.ErrSlotCredentialPending),
// not a failure of the read: the launcher's connection closes before it answers, as the launchers of
// a pod being replaced close theirs, or the read's context ends first, as at the bound of apiTimeout
// each ask is held to (call). The row that asked waits on its backoff, and its next ask reaches the
// launcher that connects then.
//
// The control: an answer that carries Error is a failure of the read, which is no wait.
func TestACheckThatReachesNoAnswerWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		end   func(l *checkingLauncher, check shimwire.LauncherCredentialCheck, cancel context.CancelFunc)
		waits bool
	}{
		{name: "the launcher's connection closes before it answers", waits: true,
			end: func(l *checkingLauncher, _ shimwire.LauncherCredentialCheck, _ context.CancelFunc) {
				_ = l.conn.Close()
			}},
		{name: "the read's context ends before an answer comes", waits: true,
			end: func(_ *checkingLauncher, _ shimwire.LauncherCredentialCheck, cancel context.CancelFunc) { cancel() }},
		{name: "control: the launcher answers with Error",
			end: func(l *checkingLauncher, check shimwire.LauncherCredentialCheck, _ context.CancelFunc) {
				_ = l.writer.WriteFrame(shimwire.LauncherCredentialCheckResult{ID: check.ID, Error: "the gh file is not under the slot's gh directory"})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var acting atomic.Value
			g := newRig(t, nil, actingOwner(&acting))
			g.spawn(rootSpec(t))
			storeOwner(g)
			scripted := connectScripted(t, g, rootToken)
			ctx, cancel := context.WithCancel(g.ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- g.r.SlotHoldsCredential(ctx, rootToken, claim.RoleArchitect) }()
			tc.end(scripted, testwait.Receive(t, "the check the read sends", scripted.asked), cancel)
			err := testwait.Receive(t, "the read", done)
			if waits := errors.Is(err, runtime.ErrSlotCredentialPending) && errors.Is(err, wait.ErrWaiting); waits != tc.waits || err == nil {
				t.Fatalf("SlotHoldsCredential where %s = %v; want a wait that is runtime.ErrSlotCredentialPending: %t", tc.name, err, tc.waits)
			}
		})
	}
}

// The App a slot is written for on request is the App of the step's role on the slot's own issue:
// on the rig's issue, whose plan defines coder of the type implementation and prober of the type
// testing, WriteSlotCredential of the architect while it does coder writes the implement App's
// lease and while it does prober the review App's, read on the issue the slot's Secret records. The
// architect's slot has a launcher that answers a credential check: on one that cannot, the slot
// keeps the owner's own App (slotActsAs).
func TestASlotCredentialIsTheAppOfTheStepsRoleOnItsIssue(t *testing.T) {
	t.Parallel()
	var acting atomic.Value
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue), actingOwner(&acting))
	g.spawn(rootSpec(t))
	storeOwner(g)
	connectChecking(t, g, rootToken, true, "")
	sandbox := SandboxName(rootToken)
	for _, tc := range []struct {
		role   claim.Role
		prefix string
	}{
		{"coder", "ghs_implement_"},
		{"prober", "ghs_review_"},
		{"coder", "ghs_implement_"},
	} {
		acting.Store(tc.role)
		if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
			t.Fatalf("WriteSlotCredential(the architect) while it does %s = %v", tc.role, err)
		}
		if got := slotToken(t, g, sandbox, claim.RoleArchitect); !strings.HasPrefix(got, tc.prefix) {
			t.Fatalf("the architect's Secret holds %q after the write while it does %s, want a token that begins %s", got, tc.role, tc.prefix)
		}
	}
}
