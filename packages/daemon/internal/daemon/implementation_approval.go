package daemon

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) waitForImplementationApproval(ctx context.Context, issue record.Issue, start record.SuperviseRequest, token claim.Token, machine *supervise.Machine) error {
	if len(r.gatedSteps) == 0 || start.Entry == 0 || start.News || !workflowStart(start) ||
		(start.Phase != phase.Implementing && start.Phase != phase.Step) {
		return nil
	}
	if machine != nil {
		held := machine.Claim()
		if held.Generation == start.Generation && (held.GivenEntryOf(start.Role) >= start.Entry || held.HoldsEntryOf(start.Role, start.Entry)) {
			return nil
		}
	}
	var typ stepplan.Type
	var document string
	var version int
	var task string
	var refs []stepplan.RequirementRef
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfEntry(ctx, tx, issue.Key, start.Generation, token, start.Role, start.Entry)
		if err != nil {
			return err
		}
		if !found || run.Ref.Kind() != record.PlaceStep || (start.PlanTask != "" && run.Ref.Place().Task != start.PlanTask) {
			return fmt.Errorf("no step record for the start of %s at entry %d", start.Role, start.Entry)
		}
		task = run.Ref.Place().Task
		if start.Phase == phase.Implementing && run.PlanArtifact == "" && run.PlanVersion == 0 && start.PlanTask == "" {
			typ = stepplan.TypeImplementation
			return nil
		}
		typ = stepplan.Type(run.Kept.Type)
		if typ != "" && typ != stepplan.TypeImplementation {
			return nil
		}
		var storedType stepplan.Type
		storedType, document, version, refs, err = record.ImplementationTask(ctx, tx, run.Ref)
		if typ == "" {
			typ = storedType
		}
		if err == nil && (run.PlanArtifact != document || run.PlanVersion != version) {
			document, version, refs = run.PlanArtifact, run.PlanVersion, nil
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("read implementation start of %s: %w", issue.Key, err)
	}
	if typ != stepplan.TypeImplementation {
		return nil
	}
	if r.dispatch == nil {
		return fmt.Errorf("read implementation approval of %s: no Dispatch client", issue.Key)
	}
	view, err := r.dispatch.IssueRow(ctx, issue.Key)
	if err != nil {
		return fmt.Errorf("read the design documents of %s: %w", issue.Key, err)
	}
	if view.Key != issue.Key {
		return fmt.Errorf("read the design documents of %s: Dispatch answered for %s", issue.Key, view.Key)
	}
	if refs == nil && document != "" {
		refs, err = r.readLegacyTaskCitations(ctx, view, task, document, version)
		if err != nil {
			return err
		}
	}
	read := implementationDesign{runner: r, owner: view, issues: map[string]dispatch.Issue{view.Key: view}}
	for _, scope := range implementationScopes(issue.Key, refs) {
		approved, err := read.approved(ctx, scope)
		if err != nil {
			return fmt.Errorf("read implementation approval for task %s of %s: %w", task, issue.Key, err)
		}
		if !approved {
			return wait.Errorf("implementation of task %s of %s waits for approved requirements and verification of %s%s", task, issue.Key, dispatch.DocumentRef(scope.Issue, scope.Slug == "", scope.Slug), scope.pin())
		}
	}
	return nil
}

func (r *outbox) readLegacyTaskCitations(ctx context.Context, issue dispatch.Issue, task, artifact string, version int) ([]stepplan.RequirementRef, error) {
	doc, err := r.dispatch.PlanDocument(ctx, artifact, version)
	if err != nil {
		return nil, fmt.Errorf("read task %s of plan %s at version %d: %w", task, artifact, version, err)
	}
	if doc.ArtifactID != artifact || doc.Version != version || doc.IssueKey != issue.Key {
		return nil, fmt.Errorf("plan %s at version %d was not read for %s", artifact, version, issue.Key)
	}
	at := slices.IndexFunc(doc.Blocks, func(block dispatch.DocumentBlock) bool {
		return block.ID == task && block.Type == stepplan.TaskBlockType
	})
	if at < 0 {
		return nil, fmt.Errorf("plan %s at version %d contains no task %s", artifact, version, task)
	}
	attrs := doc.Blocks[at].Attributes
	document := ""
	var types map[string]string
	if attrs["parent"] != "" {
		if artifact == issue.PrimaryArtifactID {
			document = dispatch.DocumentRef(issue.Key, true, "")
		} else {
			artifacts, err := r.dispatch.Artifacts(ctx, issue.Key)
			if err != nil {
				return nil, err
			}
			for _, saved := range artifacts {
				if saved.ID == artifact {
					document = dispatch.DocumentRef(issue.Key, false, saved.Slug)
					break
				}
			}
			if document == "" {
				return nil, fmt.Errorf("plan %s has no document name on %s", artifact, issue.Key)
			}
		}
		types = make(map[string]string, len(doc.Blocks))
		for _, block := range doc.Blocks {
			types[block.ID] = block.Type
		}
	}
	return stepplan.RequirementRefs(attrs, document, types)
}

type implementationScope struct {
	Issue, Slug string
	Version     int
	Blocks      []string
}

func (s implementationScope) pin() string {
	if s.Version == 0 {
		return ""
	}
	return fmt.Sprintf("@v%d", s.Version)
}

func implementationScopes(owner string, refs []stepplan.RequirementRef) []implementationScope {
	var scopes []implementationScope
	own := false
	for _, ref := range refs {
		own = own || (ref.Issue == owner && ref.Slug == "")
		at := slices.IndexFunc(scopes, func(scope implementationScope) bool {
			return scope.Issue == ref.Issue && scope.Slug == ref.Slug && scope.Version == ref.Version
		})
		if at < 0 {
			at = len(scopes)
			scopes = append(scopes, implementationScope{Issue: ref.Issue, Slug: ref.Slug, Version: ref.Version})
		}
		scopes[at].Blocks = append(scopes[at].Blocks, ref.Block)
	}
	if !own {
		scopes = append(scopes, implementationScope{Issue: owner})
	}
	slices.SortStableFunc(scopes, func(a, b implementationScope) int {
		switch {
		case a.Issue != owner && b.Issue == owner:
			return -1
		case a.Issue == owner && b.Issue != owner:
			return 1
		default:
			return 0
		}
	})
	return scopes
}

type implementationDesign struct {
	runner               *outbox
	owner                dispatch.Issue
	issues               map[string]dispatch.Issue
	histories            map[string][]core.DesignReview
	gates                map[record.DesignStep]record.DesignGate
	approvedAncestorRefs []stepplan.RequirementRef
}

func (d *implementationDesign) ancestor(ctx context.Context, key string) (dispatch.Issue, bool, error) {
	if known, ok := d.issues[key]; ok {
		return known, true, nil
	}
	seen := map[string]bool{d.owner.Key: true}
	for next := d.owner.Parent; next != nil && !seen[*next]; {
		ancestor, ok := d.issues[*next]
		if !ok {
			var err error
			ancestor, err = d.runner.dispatch.IssueRow(ctx, *next)
			if err != nil {
				return dispatch.Issue{}, false, err
			}
			if ancestor.Key != *next {
				return dispatch.Issue{}, false, fmt.Errorf("Dispatch answered for %s instead of ancestor %s", ancestor.Key, *next)
			}
			d.issues[ancestor.Key] = ancestor
		}
		if ancestor.Key == key {
			return ancestor, true, nil
		}
		seen[ancestor.Key], next = true, ancestor.Parent
	}
	return dispatch.Issue{}, false, nil
}

func (d *implementationDesign) history(ctx context.Context, document string) ([]core.DesignReview, error) {
	if read, ok := d.histories[document]; ok {
		return read, nil
	}
	reviews, err := d.runner.dispatch.Reviews(ctx, document)
	if err != nil {
		return nil, fmt.Errorf("read trusted reviews of %s: %w", document, err)
	}
	history := make([]core.DesignReview, 0, len(reviews))
	for _, row := range reviews {
		if !row.ByPerson() || (row.State != "approved" && row.State != "changes_requested") {
			continue
		}
		review := core.DesignReview{Version: row.Version, Ask: row.AskID, Approved: row.State == "approved", Reviewer: row.Actor.ID}
		if row.CarriesVersion != nil {
			review.CarriesVersion = *row.CarriesVersion
		}
		history = append(history, review)
	}
	if d.histories == nil {
		d.histories = make(map[string][]core.DesignReview)
	}
	d.histories[document] = history
	return history, nil
}

func (d *implementationDesign) approved(ctx context.Context, scope implementationScope) (bool, error) {
	issue, included, err := d.ancestor(ctx, scope.Issue)
	if err != nil || !included || issue.PrimaryArtifactID == "" || issue.VerificationArtifactID == "" {
		return false, err
	}
	spec := issue.PrimaryArtifactID
	if scope.Slug != "" {
		artifacts, err := d.runner.dispatch.Artifacts(ctx, issue.Key)
		if err != nil {
			return false, err
		}
		spec = ""
		for _, artifact := range artifacts {
			if artifact.Slug == scope.Slug && artifact.Document() {
				spec = artifact.ID
				break
			}
		}
		if spec == "" {
			return false, nil
		}
	}
	specHistory, err := d.history(ctx, spec)
	if err != nil {
		return false, err
	}
	reviews := core.ApprovedDesignVersions(specHistory, scope.Version, "")
	if len(reviews) == 0 && issue.Key == d.owner.Key && spec == issue.PrimaryArtifactID {
		version, err := d.basisVersion(ctx, record.DesignStepSpec, spec, scope.Version)
		if err != nil {
			return false, err
		}
		if version > 0 {
			reviews = []core.DesignReview{{Version: version}}
		}
	}
	if len(reviews) == 0 {
		return false, nil
	}
	specReview := reviews[0]
	if len(scope.Blocks) != 0 {
		doc, err := d.document(ctx, issue.Key, spec, specReview.Version)
		if err != nil {
			return false, err
		}
		for _, name := range scope.Blocks {
			if !slices.ContainsFunc(doc.Blocks, func(block dispatch.DocumentBlock) bool { return block.ID == name && block.Type == "requirement" }) {
				return false, nil
			}
		}
	}
	verificationHistory, err := d.history(ctx, issue.VerificationArtifactID)
	if err != nil {
		return false, err
	}
	verification := core.ApprovedDesignVersions(verificationHistory, 0, specReview.Ask)
	if len(verification) == 0 && issue.Key == d.owner.Key {
		version, err := d.basisVersion(ctx, record.DesignStepCriteria, issue.VerificationArtifactID, 0)
		if err != nil {
			return false, err
		}
		if version > 0 {
			verification = []core.DesignReview{{Version: version}}
		}
	}
	for _, review := range verification {
		otherPair := review.Ask != "" && review.Ask != specReview.Ask && slices.ContainsFunc(specHistory, func(spec core.DesignReview) bool {
			return spec.Ask == review.Ask && spec.Version != specReview.Version
		})
		var targets iter.Seq[core.VerificationTarget]
		if len(scope.Blocks) != 0 {
			doc, err := d.document(ctx, issue.Key, issue.VerificationArtifactID, review.Version)
			if err != nil {
				return false, err
			}
			targets = verificationTargets(doc.Blocks, scope)
		}
		if core.VerificationCovers(scope.Blocks, specReview.Version, otherPair, targets) {
			if scope.Issue != d.owner.Key {
				for _, name := range scope.Blocks {
					d.approvedAncestorRefs = append(d.approvedAncestorRefs, stepplan.RequirementRef{Issue: scope.Issue, Slug: scope.Slug,
						Block: name, Version: specReview.Version})
				}
			}
			return true, nil
		}
	}
	return false, nil
}

func (d *implementationDesign) document(ctx context.Context, issue, artifact string, version int) (dispatch.DocumentVersion, error) {
	doc, err := d.runner.dispatch.PlanDocument(ctx, artifact, version)
	if err != nil {
		return dispatch.DocumentVersion{}, err
	}
	if doc.ArtifactID != artifact || doc.Version != version || doc.IssueKey != issue {
		return dispatch.DocumentVersion{}, fmt.Errorf("Dispatch did not return document %s of %s at version %d", artifact, issue, version)
	}
	return doc, nil
}

func verificationTargets(blocks []dispatch.DocumentBlock, scope implementationScope) iter.Seq[core.VerificationTarget] {
	return func(yield func(core.VerificationTarget) bool) {
		for _, block := range blocks {
			if block.Type != record.CheckBlockType {
				continue
			}
			for word := range strings.FieldsSeq(block.Attributes["serves"]) {
				ref, ok := stepplan.ParseRequirementRef(word)
				if !yield(core.VerificationTarget{Block: ref.Block, Version: ref.Version, Matches: ok && ref.Issue == scope.Issue && ref.Slug == scope.Slug}) {
					return
				}
			}
		}
	}
}

func (d *implementationDesign) basisVersion(ctx context.Context, step record.DesignStep, artifact string, exact int) (int, error) {
	if d.owner.Parent == nil {
		return 0, nil
	}
	if d.gates == nil {
		err := store.TransactWith(ctx, d.runner.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			d.gates, err = d.runner.records.GatesOf(ctx, tx, d.owner.Key)
			return err
		})
		if err != nil {
			return 0, err
		}
	}
	gate := d.gates[step]
	basis, trusted := workflow.ApprovedAncestorBasis(gate)
	if !trusted || gate.ArtifactID != artifact {
		return 0, nil
	}
	ownVersion := record.RegisteredRootVersion(gate)
	if ownVersion <= 0 || (exact > 0 && exact != ownVersion) {
		return 0, nil
	}
	for _, cited := range d.approvedAncestorRefs {
		if !slices.ContainsFunc(basis.Serves, func(word string) bool {
			ref, ok := stepplan.ParseRequirementRef(word)
			return ok && ref == cited
		}) {
			return 0, nil
		}
	}
	ancestor, included, err := d.ancestor(ctx, basis.Issue)
	ancestorDocument := ancestor.PrimaryArtifactID
	if step == record.DesignStepCriteria {
		ancestorDocument = ancestor.VerificationArtifactID
	}
	if err != nil || !included || ancestor.Key == d.owner.Key || ancestorDocument != basis.ArtifactID {
		return 0, err
	}
	history, err := d.history(ctx, basis.ArtifactID)
	if err != nil {
		return 0, err
	}
	if len(core.ApprovedDesignVersions(history, basis.Version, "")) > 0 {
		return ownVersion, nil
	}
	standing, err := d.runner.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return 0, err
	}
	if standing.IssueKey == ancestor.Key && standing.LatestVersion == basis.Version &&
		standing.Version != nil && *standing.Version > 0 && *standing.Version <= standing.LatestVersion &&
		standing.Stands() && standing.ByPerson() {
		return ownVersion, nil
	}
	return 0, nil
}
