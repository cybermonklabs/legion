package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// While its owner does a step, the architect's slot holds the App of that step: the rig's
// credential names its App in its token (staticCredentialToken). With the runtime's ActsAs
// answering the implementer for the architect of LEGION-208, a refresh tick writes the architect's
// slot with the implement App's token; with ActsAs answering acceptance, the owner's accepting
// step, the next tick writes the review App's, the App of the role acceptance, over the implement
// App's; once ActsAs answers none, the step having ended, a tick writes the review App's again
// after the implement App's; and a launch of the architect into the kept pod while ActsAs answers
// the implementer writes the implement App's token, its start frame naming the digest of that
// token.
func TestTheOwnersSlotHoldsTheAppOfItsStep(t *testing.T) {
	t.Parallel()
	var acting atomic.Value
	g := newRig(t, nil, actingOwner(&acting))
	acting.Store(claim.RoleImplementer)
	g.spawn(rootSpec(t))
	issue := SandboxName(rootToken)
	before := g.pod(issue).UID
	storeOwner(g)
	held := func() string {
		t.Helper()
		return slotToken(t, g, issue, claim.RoleArchitect)
	}
	implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)

	for _, tick := range []struct {
		acting claim.Role
		want   string
		while  string
	}{
		{claim.RoleImplementer, implement, "while its owner does the implementer step"},
		{claim.RoleAcceptance, review, "while its owner does the accepting step"},
		{claim.RoleImplementer, implement, "while its owner does the implementer step again"},
		{"", review, "once its owner's step ended"},
	} {
		acting.Store(tick.acting)
		g.r.refreshGitHubCredentials(g.ctx)
		if got := held(); got != tick.want {
			t.Fatalf("the architect slot holds %q after a tick %s, want %q", got, tick.while, tick.want)
		}
	}

	acting.Store(claim.RoleImplementer)
	again := rootSpec(t)
	again.Generation++
	g.spawn(again)
	if after := g.pod(issue).UID; after != before {
		t.Fatalf("the architect's launch replaced the pod (%s, then %s), want it kept", before, after)
	}
	if got := held(); got != implement {
		t.Fatalf("the architect slot holds %q after its launch while its owner does the implementer step, want %q", got, implement)
	}
	sum := sha256.Sum256([]byte(implement))
	if start := lastStart(t, g, rootToken); start.GitHubCredential == nil || start.GitHubCredential.TokenDigest != hex.EncodeToString(sum[:]) {
		t.Fatalf("the architect's start frame names the credential %+v, want the digest of %q", start.GitHubCredential, implement)
	}
}

// While its owner does a step of another App, a refresh tick and the outbox's write of the slot
// (WriteSlotCredential) each write the architect's slot for the owner's own App where the launcher
// of that slot connected from the pod said in its hello that it answers no credential check, a
// launcher of an image before the check, and the check of the step's App answers that the slot
// waits for the pod's update round (runtime.ErrAwaitsPodUpdate): the daemon tells the owner no
// such act until a launcher of its slot says the slot holds that App, which this one never says,
// so the slot keeps the owner's own App for the whole wait. Once a launcher that answers the check
// connects from the pod, the next tick writes the step's App.
//
// The control: a write that judges the slot by ActsAs alone (effectiveSlotApp) writes the implement
// App's token over the launcher that cannot check, at the tick and at the outbox's write.
func TestARefreshKeepsTheOwnersOwnAppOnALauncherThatCannotCheck(t *testing.T) {
	t.Parallel()
	var acting atomic.Value
	g := newRig(t, nil, actingOwner(&acting), withoutCredentialCheck())
	g.spawn(rootSpec(t))
	issue := SandboxName(rootToken)
	pod := string(g.pod(issue).UID)
	storeOwner(g)
	implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)
	acting.Store(claim.RoleImplementer)

	g.r.refreshGitHubCredentials(g.ctx)
	if got := slotToken(t, g, issue, claim.RoleArchitect); got != review {
		t.Fatalf("the architect slot holds %q after a tick over a launcher that cannot check, want the owner's own App's %q", got, review)
	}
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatalf("WriteSlotCredential(the architect) over a launcher that cannot check = %v", err)
	}
	if got := slotToken(t, g, issue, claim.RoleArchitect); got != review {
		t.Fatalf("the architect slot holds %q after the outbox's write over a launcher that cannot check, want the owner's own App's %q", got, review)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("SlotHoldsCredential(the implementer) over a launcher that cannot check = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}

	g.r.launchers.accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: pod, LauncherID: "checks", CredentialWait: true, CredentialCheck: true})
	g.r.refreshGitHubCredentials(g.ctx)
	if got := slotToken(t, g, issue, claim.RoleArchitect); got != implement {
		t.Fatalf("the architect slot holds %q after a tick over a launcher that checks, want the implement App's %q", got, implement)
	}
}
