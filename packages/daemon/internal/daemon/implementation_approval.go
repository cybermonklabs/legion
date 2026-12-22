package daemon

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/designreview"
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
	var prior bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfEntry(ctx, tx, issue.Key, start.Generation, token, start.Role, start.Entry)
		if err != nil {
			return err
		}
		if !found || run.Ref.Kind() != record.PlaceStep || (start.PlanTask != "" && run.Ref.Place().Task != start.PlanTask) {
			return fmt.Errorf("no step record for the start of %s at entry %d", start.Role, start.Entry)
		}
		task = run.Ref.Place().Task
		typ = stepplan.Type(run.Kept.Type)
		if start.Phase == phase.Implementing && run.PlanArtifact == "" && run.PlanVersion == 0 && start.PlanTask == "" {
			typ = stepplan.TypeImplementation
		} else if typ == "" || typ == stepplan.TypeImplementation {
			var storedType stepplan.Type
			storedType, document, version, refs, err = record.ImplementationTask(ctx, tx, run.Ref)
			if err != nil {
				return err
			}
			if typ == "" {
				typ = storedType
			}
			if run.PlanArtifact != document || run.PlanVersion != version {
				document, version, refs = run.PlanArtifact, run.PlanVersion, nil
			}
		}
		if typ == stepplan.TypeImplementation && run.Ref.Starts() > 0 {
			prior, err = record.HasEarlierImplementationRun(ctx, tx, run.Ref)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("read implementation start of %s: %w", issue.Key, err)
	}
	if typ != stepplan.TypeImplementation || prior {
		return nil
	}
	if r.dispatch == nil {
		return fmt.Errorf("read implementation approval of %s: no Dispatch client", issue.Key)
	}
	view, err := r.dispatch.IssueRow(ctx, issue.Key)
	if err != nil {
		return approvalReadWait("read the design documents of %s: %w", issue.Key, err)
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
	scopes, err := read.implementationScopes(ctx, refs)
	if err != nil {
		return approvalReadWait("implementation of task %s of %s waits for its Dispatch ancestry: %w", task, issue.Key, err)
	}
	for _, scope := range scopes {
		subject := read.issues[scope.Issue]
		if scope.Issue == issue.Key && !claim.IsTreeRoot(issue.Key, issue.Tree) {
			scope = implementationScope{Issue: issue.Tree}
			root, included, err := read.ancestor(ctx, issue.Tree)
			if err != nil {
				return approvalReadWait("read tree root %s in the Dispatch ancestry of %s: %w", issue.Tree, issue.Key, err)
			}
			if !included {
				return r.deferImplementationApproval(fmt.Sprintf("%s is not an ancestor of %s in Dispatch; waiting for Legion to move it to its new tree", issue.Tree, issue.Key))
			}
			subject = root
		}
		missing, err := read.approvalMissing(ctx, subject, scope)
		if err != nil {
			return fmt.Errorf("read implementation approval for task %s of %s: %w", task, issue.Key, err)
		}
		if missing != "" {
			return r.implementationApprovalWait(task, issue.Key, scope, missing)
		}
	}
	return nil
}

func (r *outbox) implementationApprovalWait(task, issue string, scope implementationScope, missing string) error {
	ref := dispatch.DocumentRef(scope.Issue, scope.Slug == "", scope.Slug) + scope.pin()
	return r.deferImplementationApproval(fmt.Sprintf("Implementation approval: task %s of %s waits for %s (scope %s)", task, issue, missing, ref))
}

type implementationApprovalWaiting struct{ routineWaiting }

func (r *outbox) deferImplementationApproval(reason string) error {
	// An approval can arrive while the start is leased; the wake skips leased starts.
	return implementationApprovalWaiting{routineWaiting{err: wait.Until(r.now().Add(10*time.Minute), reason)}}
}

func approvalReadWait(format string, args ...any) error {
	return routineWaiting{err: wait.Errorf(format, args...)}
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

func (d *implementationDesign) implementationScopes(ctx context.Context, refs []stepplan.RequirementRef) ([]implementationScope, error) {
	owner := d.owner.Key
	var scopes []implementationScope
	for _, ref := range refs {
		_, included, err := d.ancestor(ctx, ref.Issue)
		if err != nil {
			return nil, fmt.Errorf("check citation of %s: %w", ref.Issue, err)
		}
		if !included {
			continue
		}
		at := slices.IndexFunc(scopes, func(scope implementationScope) bool {
			return scope.Issue == ref.Issue && scope.Slug == ref.Slug && scope.Version == ref.Version
		})
		if at < 0 {
			at = len(scopes)
			scopes = append(scopes, implementationScope{Issue: ref.Issue, Slug: ref.Slug, Version: ref.Version})
		}
		scopes[at].Blocks = append(scopes[at].Blocks, ref.Block)
	}
	if len(scopes) == 0 {
		return []implementationScope{{Issue: owner}}, nil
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
	return scopes, nil
}

type implementationDesign struct {
	runner               *outbox
	owner                dispatch.Issue
	issues               map[string]dispatch.Issue
	histories            map[string][]designreview.Review
	gates                map[record.DesignStep]record.DesignGate
	approvedAncestorRefs []stepplan.RequirementRef
}

func (d *implementationDesign) ancestor(ctx context.Context, key string) (dispatch.Issue, bool, error) {
	if known, ok := d.issues[key]; ok {
		return known, true, nil
	}
	seen := map[string]bool{d.owner.Key: true}
	for next := d.owner.Parent; next != nil; {
		if seen[*next] {
			return dispatch.Issue{}, false, fmt.Errorf("Dispatch ancestry of %s repeats %s", d.owner.Key, *next)
		}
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

func (d *implementationDesign) history(ctx context.Context, document string) ([]designreview.Review, error) {
	if read, ok := d.histories[document]; ok {
		return read, nil
	}
	reviews, err := d.runner.dispatch.Reviews(ctx, document)
	if err != nil {
		return nil, approvalReadWait("read trusted reviews of %s: %w", document, err)
	}
	history := make([]designreview.Review, 0, len(reviews))
	for _, row := range reviews {
		if !row.ByPerson() || (row.State != "approved" && row.State != "changes_requested") {
			continue
		}
		history = append(history, designreview.Review{Version: row.Version, Approved: row.State == "approved"})
	}
	if d.histories == nil {
		d.histories = make(map[string][]designreview.Review)
	}
	d.histories[document] = history
	return history, nil
}

func (d *implementationDesign) approvalMissing(ctx context.Context, issue dispatch.Issue, scope implementationScope) (string, error) {
	spec := issue.PrimaryArtifactID
	if scope.Slug != "" {
		artifacts, err := d.runner.dispatch.Artifacts(ctx, issue.Key)
		if err != nil {
			return "", approvalReadWait("read design artifacts of %s: %w", issue.Key, err)
		}
		spec = ""
		for _, artifact := range artifacts {
			if artifact.Slug == scope.Slug && artifact.Document() {
				spec = artifact.ID
				break
			}
		}
	}
	own := issue.Key == d.owner.Key
	specVersion, err := d.approvedVersion(ctx, spec, scope.Version, record.DesignStepSpec, own && spec == issue.PrimaryArtifactID)
	if err != nil {
		return "", err
	}
	if specVersion == 0 {
		return "a person's spec approval", nil
	}
	if len(scope.Blocks) != 0 {
		doc, err := d.document(ctx, issue.Key, spec, specVersion)
		if err != nil {
			return "", err
		}
		for _, name := range scope.Blocks {
			if !slices.ContainsFunc(doc.Blocks, func(block dispatch.DocumentBlock) bool { return block.ID == name && block.Type == "requirement" }) {
				return fmt.Sprintf("an approved spec containing requirement %s", name), nil
			}
		}
	}
	verificationVersion, err := d.approvedVersion(ctx, issue.VerificationArtifactID, 0, record.DesignStepCriteria, own)
	if err != nil {
		return "", err
	}
	if verificationVersion == 0 {
		return "a person's Verification approval", nil
	}
	if len(scope.Blocks) != 0 {
		doc, err := d.document(ctx, issue.Key, issue.VerificationArtifactID, verificationVersion)
		if err != nil {
			return "", err
		}
		if !designreview.VerificationCovers(scope.Blocks, specVersion, verificationTargets(doc.Blocks, scope)) {
			return "the latest approved Verification to cover the cited requirements", nil
		}
	}
	if !own {
		for _, name := range scope.Blocks {
			d.approvedAncestorRefs = append(d.approvedAncestorRefs, stepplan.RequirementRef{Issue: scope.Issue, Slug: scope.Slug,
				Block: name, Version: specVersion})
		}
	}
	return "", nil
}

func (d *implementationDesign) approvedVersion(ctx context.Context, document string, exact int, step record.DesignStep, mayUseBasis bool) (int, error) {
	if document == "" {
		return 0, nil
	}
	history, err := d.history(ctx, document)
	if err != nil {
		return 0, err
	}
	if approved := designreview.ApprovedVersions(history, exact); len(approved) != 0 {
		return approved[0].Version, nil
	}
	if mayUseBasis {
		return d.basisVersion(ctx, step, document, exact)
	}
	return 0, nil
}

func (d *implementationDesign) document(ctx context.Context, issue, artifact string, version int) (dispatch.DocumentVersion, error) {
	doc, err := d.runner.dispatch.PlanDocument(ctx, artifact, version)
	if err != nil {
		return dispatch.DocumentVersion{}, approvalReadWait("read document %s of %s at version %d: %w", artifact, issue, version, err)
	}
	if doc.ArtifactID != artifact || doc.Version != version || doc.IssueKey != issue {
		return dispatch.DocumentVersion{}, fmt.Errorf("Dispatch did not return document %s of %s at version %d", artifact, issue, version)
	}
	return doc, nil
}

func verificationTargets(blocks []dispatch.DocumentBlock, scope implementationScope) iter.Seq[designreview.VerificationTarget] {
	return func(yield func(designreview.VerificationTarget) bool) {
		for _, block := range blocks {
			if block.Type != record.CheckBlockType {
				continue
			}
			for word := range strings.FieldsSeq(block.Attributes["serves"]) {
				ref, ok := stepplan.ParseRequirementRef(word)
				if !yield(designreview.VerificationTarget{Block: ref.Block, Version: ref.Version, Matches: ok && ref.Issue == scope.Issue && ref.Slug == scope.Slug}) {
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
	if err != nil {
		return 0, approvalReadWait("read Dispatch ancestry for approval basis %s: %w", basis.Issue, err)
	}
	ancestorDocument := ancestor.PrimaryArtifactID
	if step == record.DesignStepCriteria {
		ancestorDocument = ancestor.VerificationArtifactID
	}
	if !included || ancestor.Key == d.owner.Key || ancestorDocument != basis.ArtifactID {
		return 0, nil
	}
	history, err := d.history(ctx, basis.ArtifactID)
	if err != nil {
		return 0, err
	}
	if len(designreview.ApprovedVersions(history, basis.Version)) > 0 {
		return ownVersion, nil
	}
	standing, err := d.runner.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return 0, approvalReadWait("read approval of %s for %s: %w", basis.ArtifactID, basis.Issue, err)
	}
	if standing.IssueKey == ancestor.Key && standing.LatestVersion == basis.Version &&
		standing.Version != nil && *standing.Version > 0 && *standing.Version <= standing.LatestVersion &&
		standing.Stands() && standing.ByPerson() {
		return ownVersion, nil
	}
	return 0, nil
}
