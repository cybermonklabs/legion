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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAnOpeningOwedWhileAHoldersNewsWaitsIsToldByThatNewsOnce(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		changes := documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}
		if pair.To == 4 {
			changes = documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
				Sections: []documents.ArtifactSectionChange{{Heading: "Design", Change: documents.ChangeChanged}}}
		}
		return changes, nil
	}
	token := mustClaimToken(t, pathRoot, claim.RoleReviewer)

	r.reviewerBetweenTurns(pathRoot)
	r.wantTold("after the reviewer's start", pathRoot, record.AudienceHolder, 3, false)
	r.queueNews(pathRoot)

	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
	closed := r.publishedTo(token)
	if len(closed) != 1 || !strings.HasPrefix(closed[0], "The design gate of LEGION-800 closed") {
		t.Fatalf("the reviewer's role messages after the changes request = %q, want the one closed message", closed)
	}

	mark := r.lastRowID()
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 3, true)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))

	heard := r.hearsOnce(pathRoot, claim.RoleReviewer)
	const opened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	if strings.Count(heard.text, opened) != 1 || !strings.Contains(heard.text, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the reviewer hears %q, want it to lead with the opening once, %q, and tell version 4", heard.text, opened)
	}
	r.wantTold("once the news was told", pathRoot, record.AudienceHolder, 4, false)
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer since the approval = %+v, want none: the news that waited told the opening", addressed)
	}
	if published := r.publishedTo(token); len(published) != 1 {
		t.Fatalf("the reviewer's role topic carried %q, want the closed message alone", published)
	}

	mark = r.lastRowID()
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after version 5 = %d, want the one its approval queued", len(got))
	}
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if heard := r.hears(pathRoot, claim.RoleReviewer); len(heard) != 0 {
		t.Fatalf("the reviewer hears %+v after a carried ask-only version, want nothing", heard)
	}
	r.wantTold("after the carried ask-only version", pathRoot, record.AudienceHolder, 5, false)
}

func TestAMemberThatLeftAcceptingBeforeItsArchitectsSendIsToldByItsMerger(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Implementing}, pathMember{key: pathChild, parent: pathRoot, at: phase.Reviewing})
	r.told(pathRoot, record.AudienceHolder, 5)
	r.told(pathChild, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 5)
	architectToken := mustClaimToken(t, pathRoot, claim.RoleArchitect)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot,
		Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	r.run(startOf(pathRoot, claim.RoleArchitect, false))
	r.connect(pathRoot, claim.RoleArchitect)

	r.complete(pathChild)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move into accepting = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleArchitect, true)); len(got) != 1 {
		t.Fatalf("the root architect's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	if got := r.held(wordsFor(t, pathRoot, claim.RoleArchitect)); len(got) != 1 {
		t.Fatalf("the messages that wait for the architect = %+v, want the one that tells it of %s", got, pathChild)
	}

	var entry record.StepEntry
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := record.NewStore().Issue(r.ctx, tx, pathChild)
		if err != nil || recorded == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", pathChild, err, recorded != nil)
		}
		entry, err = record.NewStore().OpenStep(r.ctx, tx, pathChild, recorded.Generation, "")
		return err
	}); err != nil {
		t.Fatalf("read %s's run of accepting: %v", pathChild, err)
	}
	signOff := intake.SignOff{Issue: pathChild, By: architectToken, Generation: readIssue(t, r.pool, pathChild).Generation, Entry: entry}
	applyFact(t, r.pool, "api", "sign-off-"+pathChild, signOff, r.engine, r.admission)
	r.complete(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase != phase.Merging {
		t.Fatalf("%s stands in %s after its retro's completion, want merging", pathChild, issue.Phase)
	}
	if got := r.run(startOf(pathChild, claim.RoleMerger, false)); len(got) != 1 {
		t.Fatalf("the merger's start rows = %d, want the one the move wrote", len(got))
	}

	if heard := r.hears(pathRoot, claim.RoleArchitect); len(heard) != 0 {
		t.Fatalf("the architect hears %+v, want nothing: its news named only a member it no longer holds", heard)
	}
	r.connect(pathChild, claim.RoleMerger)
	r.wantTold("before the merger hears the words of its start", pathChild, record.AudienceHolder, 4, false)
	heard := r.hearsOnce(pathChild, claim.RoleMerger)
	for _, want := range []string{"version 5, since version 4, which your phase last took", `"Design" changed`, `"r2" changed`} {
		if !strings.Contains(heard.text, want) {
			t.Fatalf("the merger hears %q, want it to say %q: the architect was never told the member's news", heard.text, want)
		}
	}
	r.wantTold("once the merger heard the words of its start", pathChild, record.AudienceHolder, 5, false)
}
