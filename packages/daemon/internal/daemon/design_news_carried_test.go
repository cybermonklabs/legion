package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	carriedOpened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	pathChecks    = "artifact-800-checks"
)

func (r *newsPathRig) reviewerBetweenTurns(key string) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, key, claim.RoleReviewer)
	r.complete(key)
	r.run(startOf(key, claim.RoleReviewer, false))
	reviewer, _ := r.connect(key, claim.RoleReviewer)
	if heard := r.hears(key, claim.RoleReviewer); len(heard) != 0 {
		r.t.Fatalf("the reviewer of %s hears %+v at its start, want nothing: the case's own premise", key, heard)
	}
	r.startTurn(reviewer)
	endTurn(r.ctx, r.t, reviewer, token)
	return reviewer, token
}

func (r *newsPathRig) queueNews(key string) {
	r.t.Helper()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		r.t.Fatal("no design_changes row ran, want the one the move into reviewing queued")
	}
	if got := r.run(startOf(key, claim.RoleReviewer, true)); len(got) != 1 {
		r.t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	if got := r.held(wordsFor(r.t, key, claim.RoleReviewer)); len(got) != 1 {
		r.t.Fatalf("the messages that wait for the reviewer = %+v, want the one of its news-only start", got)
	}
}

func (r *newsPathRig) closeAndReopen() {
	r.t.Helper()
	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
}

func (r *newsPathRig) restartDaemon() {
	r.t.Helper()
	held := r.sup.deps.Store
	if gated, ok := held.(launchGatedStore); ok {
		held = gated.Store
	}
	st, ok := held.(*store.Store)
	if !ok {
		r.t.Fatalf("the rig's claim store is %T, want the daemon's", held)
	}
	stored, err := snapshotClaims(r.ctx, st, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	deps := r.sup.deps
	r.sup.stop()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	sup.deps = deps
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.sup, r.conns, r.runner.supervisor = sup, deps.Conns.(*fake.Conns), sup
}

func (r *newsPathRig) reconnect(key string, role claim.Role, streaming bool) (*supervise.Machine, *fake.Conn) {
	r.t.Helper()
	token := mustClaimToken(r.t, key, role)
	machine, found := r.sup.Machine(token)
	if !found {
		r.t.Fatalf("the booted daemon restored no claim of %s's %s", key, role)
	}
	conn := fake.NewConn()
	conn.SetStreaming(streaming)
	r.conns.Register(token, conn)
	return machine, conn
}

func (r *newsPathRig) hello(machine *supervise.Machine) {
	r.t.Helper()
	held := machine.Claim()
	if err := machine.Handle(r.ctx, supervise.StreamHello{Claim: held.Token, Generation: held.Generation}); err != nil {
		r.t.Fatalf("hello of %s: %v", held.Token, err)
	}
	testwait.Returns(r.t, string(held.Token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *newsPathRig) sweepNews() {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(), dispatchProject: "LEGION",
		log: quietLogger()}
	if err := w.queueOwedDesignNews(r.ctx); err != nil {
		r.t.Fatalf("the sweep's queue of owed news: %v", err)
	}
}

func TestAReopeningOfTheGateAfterItsOpeningWasToldIsToldAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.reviewerBetweenTurns(pathRoot)
	r.queueNews(pathRoot)
	r.closeAndReopen()
	if heard := r.hearsOnce(pathRoot, claim.RoleReviewer); strings.Count(heard.text, carriedOpened) != 1 {
		t.Fatalf("the reviewer hears %q, want the news to lead with the opening, once", heard.text)
	}
	r.wantTold("once the first opening was told", pathRoot, record.AudienceHolder, 4, false)

	r.closeAndReopen()
	r.wantTold("at the second reopening", pathRoot, record.AudienceHolder, 4, true)
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	if heard := r.hearsOnce(pathRoot, claim.RoleReviewer); strings.Count(heard.text, carriedOpened) != 1 {
		t.Fatalf("the reviewer hears %q after the sweep, want the reopening told once", heard.text)
	}
	r.wantTold("once the reopening was told", pathRoot, record.AudienceHolder, 4, false)
}

func (r *newsPathRig) checksEvent(kind intake.DispatchArtifactKind, version int) {
	r.t.Helper()
	r.marks++
	fact := intake.DispatchArtifact{Key: r.root, ArtifactID: pathChecks, Kind: kind, Version: version, Mark: record.EventMark{Seq: r.marks}}
	if kind == intake.DispatchArtifactApproved {
		fact.Actor = dispatch.Actor{Kind: "user", ID: "alice"}
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("checks-%s-%d-%d", kind, version, r.marks), fact, r.engine, r.admission)
}

func TestAnOpenedMessageAndACloseSettleTheOpeningSoADecisionOnlyVersionSendsNothing(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: r.root, Step: record.DesignStepCriteria, ArtifactID: pathChecks,
			LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: r.marks}, EverOpened: true}); err != nil {
			return err
		}
		for _, told := range []struct {
			issue    string
			audience record.DesignAudience
			versions map[record.DesignStep]int
		}{
			{pathRoot, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 1}},
			{pathRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 1}},
			{pathChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3}},
		} {
			if err := r.records.RaiseTold(r.ctx, tx, told.issue, told.audience, "", raisedTo(told.versions), time.Now()); err != nil {
				return err
			}
		}
		return nil
	})

	_, token := r.reviewerBetweenTurns(pathChild)
	r.queueNews(pathChild)

	r.checksEvent(intake.DispatchArtifactVersion, 2)
	r.checksEvent(intake.DispatchArtifactApproved, 2)
	r.run(ofKind(record.OutboxKindRoleMessage))
	r.wantTold("at the opening", pathChild, record.AudienceHolder, 3, true)

	r.checksEvent(intake.DispatchArtifactVersion, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if heard := r.hearsOnce(pathChild, claim.RoleReviewer); len(heard.news.Items) != 1 || heard.news.Items[0].To != 4 || strings.Contains(heard.text, "opened") {
		t.Fatalf("the reviewer hears %+v while the gate is closed, want spec 4 and nothing of an opening", heard)
	}
	if took, _ := r.toldOf(pathChild, record.AudienceHolder).Took(record.DesignStepSpec); took != 4 {
		t.Fatalf("the reviewer took spec %d once it was told, want 4", took)
	}

	r.checksEvent(intake.DispatchArtifactApproved, 3)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if published := r.publishedTo(token); len(published) == 0 || !strings.HasPrefix(published[len(published)-1], "The design gate of LEGION-800 opened") {
		t.Fatalf("the reviewer's role messages = %q, want the opened message last", published)
	}

	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		if pair.ArtifactID == pathDoc && pair.To == 5 {
			return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
		}
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []documents.ArtifactSectionChange{{Heading: "Checks", Change: documents.ChangeChanged}}}, nil
	}
	mark := r.lastRowID()
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathChild, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if heard := r.hears(pathChild, claim.RoleReviewer); len(heard) != 0 {
		t.Fatalf("the reviewer hears %+v after a carried ask-only version, want nothing", heard)
	}
	r.wantTold("after the carried ask-only version", pathChild, record.AudienceHolder, 5, false)
}
