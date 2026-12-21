package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ApprovedAncestorBasis reads a previously validated human approval from a legacy row.
// It is evidence for that ancestor, document, and version only; a pending request proves nothing.
func ApprovedAncestorBasis(gate record.DesignGate) (record.GateBasis, bool) {
	if !gate.OnBasis() {
		return record.GateBasis{}, false
	}
	basis := gate.Basis
	if basis.Issue == "" || basis.ArtifactID == "" || basis.Version <= 0 || !record.PersonActor(basis.Approver) ||
		(basis.Approval.Seq <= 0 && basis.Approval.At.IsZero()) {
		return record.GateBasis{}, false
	}
	return *basis, true
}

func (e *Engine) tellRestingLeft(ctx context.Context, tx pgx.Tx, root record.Issue, status string) error {
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil || len(gates) == 0 {
		return err
	}
	type rest struct {
		steps []record.DesignStep
		step  record.DesignStep
		basis record.GateBasis
	}
	rests := map[string]*rest{}
	var ancestors []string
	for _, step := range record.DesignSteps {
		gate, ok := gates[step]
		if !ok {
			continue
		}
		named := gate.RestsOn
		if gate.OnBasis() && !slices.Contains(named, gate.Basis.Issue) {
			named = append(slices.Clone(named), gate.Basis.Issue)
		}
		for _, ancestor := range named {
			if !gate.RestsOnApprovedIssue(ancestor) {
				continue
			}
			at, ok := rests[ancestor]
			if !ok {
				at = &rest{step: step, basis: record.GateBasis{Issue: ancestor}}
				rests[ancestor] = at
				ancestors = append(ancestors, ancestor)
			}
			if slices.Contains(at.steps, step) {
				continue
			}
			at.steps = append(at.steps, step)
			if gate.OnBasis() && gate.Basis.Issue == ancestor {
				if at.basis.Version == 0 {
					at.step, at.basis.Version = step, gate.Basis.Version
				}
				for _, served := range gate.Basis.Serves {
					if !slices.Contains(at.basis.Serves, served) {
						at.basis.Serves = append(at.basis.Serves, served)
					}
				}
			}
		}
	}
	for _, ancestor := range ancestors {
		e.restEnded(ctx, ancestor)
		at := rests[ancestor]
		event, what := "left", fmt.Sprintf("%s left the workflow: its status is %s.", root.Key, status)
		if status == record.DoneStatus {
			event, what = "closed", fmt.Sprintf("%s is done.", root.Key)
		}
		verb := "rests"
		if len(at.steps) > 1 {
			verb = "rest"
		}
		what += fmt.Sprintf(" Its %s %s on the approval of %s. The sign-off and the close of %s, and its retro where its task has no acceptance step, no longer wait for %s.",
			stepsPhrase(at.steps), verb, ancestor, ancestor, root.Key)
		if err := e.tellRestingAncestor(ctx, tx, root, at.step, at.basis, event, what); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) tellRestingAncestor(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, event, what string) error {
	if e.cfg.Project != "" && !claim.KeyOfProject(e.cfg.Project, basis.Issue) {
		return nil
	}
	ancestor, err := e.store.Issue(ctx, tx, basis.Issue)
	if err != nil || ancestor == nil || ancestor.Tree == "" {
		return err
	}
	owner := ancestor
	if !claim.IsTreeRoot(ancestor.Key, ancestor.Tree) {
		if owner, err = e.store.Issue(ctx, tx, ancestor.Tree); err != nil || owner == nil {
			return err
		}
	}
	if live, err := record.TreeLive(ctx, e.store, tx, *owner); err != nil || !live {
		return err
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "resting-root-told", fmt.Sprintf("%s:%d:%s:%s", root.Key, root.Generation, basis.Issue, event))
	if err != nil || !fresh {
		return err
	}
	return e.notice(ctx, tx, basis.Issue, record.Notice{Kind: "resting-root", Role: claim.RoleArchitect, Version: basis.Version,
		Ref: stepRef(basis.Issue, step), Reason: what + " " + servesSentence(root.Key, basis.Issue, basis.Serves)})
}

func servesSentence(root, ancestor string, serves []string) string {
	if len(serves) == 0 {
		return fmt.Sprintf("The daemon records no requirement of %s that the checks of %s serve.", ancestor, root)
	}
	return fmt.Sprintf("The checks of %s serve these requirements of %s: %s.", root, ancestor, strings.Join(serves, ", "))
}

func restingRootsTask(ctx context.Context, tx pgx.Tx, store record.Store, ancestor string) (string, error) {
	roots, err := record.RestingRoots(ctx, tx, store, ancestor)
	if err != nil || len(roots) == 0 {
		return "", err
	}
	return fmt.Sprintf("These roots rest on the approval of %s and are still in the workflow: %s. "+
		"The daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is in the workflow (%s). "+
		"Each root's own architect, or a person, moves it.", ancestor, restingNames(roots), ancestor, signOffRestingRoot), nil
}

func restingClause(ancestor string, roots []record.RestingRoot) string {
	return fmt.Sprintf("; resting on the approval of %s and still in the workflow: %s (the daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is; each root's own architect, or a person, moves it)",
		ancestor, restingNames(roots), ancestor)
}

func restingNames(roots []record.RestingRoot) string {
	names := make([]string, len(roots))
	for i, root := range roots {
		names[i] = fmt.Sprintf("%s (its %s, in %s)", root.Key, stepsPhrase(root.Steps), root.Phase)
	}
	return strings.Join(names, ", ")
}

func stepsPhrase(steps []record.DesignStep) string {
	names := record.StepNames(steps)
	if len(names) == 1 {
		return names[0] + " step"
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " steps"
}

func documentOf(issue string, step record.DesignStep) string {
	return fmt.Sprintf("the %s of %s (%s)", step.Document(), issue, stepRef(issue, step))
}
