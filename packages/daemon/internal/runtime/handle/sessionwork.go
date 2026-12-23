package handle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type SessionWork struct {
	Resolver *Resolver
	Prompts  *prompts.Composer
	Models   []string
	ReadRole RoleReader
}

func (s SessionWork) Resolve(ctx context.Context, spec *runtime.SpawnSpec) (Work, error) {
	if spec.Session.RuntimeHandle == "" && !spec.Session.Architect {
		return Work{}, nil
	}
	if s.Resolver == nil {
		return Work{}, errors.New("cannot read Dispatch work: set dispatch.runtime_token_file to the runtime's credential file")
	}
	work, err := s.Resolver.Resolve(ctx, spec.Session)
	if err != nil {
		return Work{}, err
	}
	if work.Checkout != nil {
		repo, err := ghrepo.Parse("runtime checkout repository", work.Checkout.Repo)
		if err != nil {
			return Work{}, fmt.Errorf("read runtime checkout: %w", err)
		}
		spec.Repository = repo
	}
	return work, nil
}

func (s SessionWork) Compose(ctx context.Context, spec *runtime.SpawnSpec, work Work) error {
	start := spec.Session
	if start.Mode != "a2" && start.RuntimeHandle == "" && work.Architect == nil {
		return nil
	}
	composer := s.Prompts.ForMode(start.Mode)
	role := spec.Role
	if start.Role != "" {
		role = claim.Role(start.Role)
	}
	var overlay prompts.RepositoryRole
	if work.Checkout != nil && work.Checkout.Base != nil {
		if s.ReadRole == nil {
			return fmt.Errorf("%w: no configured role overlay reader", runtime.ErrRoleUnavailable)
		}
		text, err := s.ReadRole(ctx, spec.Repository, *work.Checkout.Base, string(role))
		if err != nil {
			return fmt.Errorf("%w: %s: %v", runtime.ErrRoleUnavailable, role, err)
		}
		overlay, err = prompts.ParseRepositoryRole(text)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", runtime.ErrRoleUnavailable, role, err)
		}
	}
	model := overlay.Model
	if work.RoleDefinition != nil {
		if overlay.Type == "" {
			overlay.Type = work.RoleDefinition.Type
		}
		if model == "" {
			model = work.RoleDefinition.Model
		}
		if overlay.Text == "" {
			overlay.Text = work.RoleDefinition.Prompt
		}
	}
	if work.Model != nil {
		model = *work.Model
	}
	if model != "" {
		if !slices.Contains(s.Models, model) {
			return fmt.Errorf("%w: the requested model is not listed for %s", runtime.ErrRoleUnavailable, role)
		}
		spec.Model = model
	}
	compose := composer.Compose
	if overlay.Mode == prompts.Replace {
		compose = composer.WorkingWithLegion
	}
	if overlay.Type != "" {
		switch overlay.Type {
		case "implementation":
			role = claim.RoleImplementer
		case "testing":
			role = claim.RoleTester
		case "review":
			role = claim.RoleReviewer
		case "planning":
			role = claim.RolePlanner
		default:
			return fmt.Errorf("%w: unknown type for %s", runtime.ErrRoleUnavailable, role)
		}
	}
	if work.Architect != nil {
		spec.ResolvedArchitectKind = work.Architect.Kind
	}
	parts, err := compose(role, spec.ArchitectKind() == "root")
	if err != nil {
		return fmt.Errorf("%w: %v", runtime.ErrRoleUnavailable, err)
	}
	spec.Prompt.RolePromptPaths = parts.RolePromptPaths
	spec.Prompt.RepositoryRole = overlay.Text
	spec.Prompt.Work = workInstructions(work)
	return nil
}

func architectInstructions(work *ArchitectWork) string {
	var out strings.Builder
	fmt.Fprintf(&out, "## Work record at launch\n\nRecord revision %d. Read `dispatch work read --issue KEY` before you decide.\n\n", work.RecordRevision)
	switch work.Kind {
	case "root":
		out.WriteString("This issue has no parent. You are its root architect.\n\n")
	case "child":
		out.WriteString("This issue has a parent. You are its child architect.\n\n")
	}
	out.WriteString("### Open obligations\n\nDecide or defer each owed item by its deadline.\n")
	if len(work.Obligations) == 0 {
		out.WriteString("\nNone.\n")
	}
	for _, owed := range work.Obligations {
		fmt.Fprintf(&out, "\n- Owed item `%s` (`%s`), source record `%s`, due %s.", owed.ObligationID, owed.Kind, owed.SourceID, owed.Deadline)
	}
	out.WriteString("\n\n### Delivery set\n\nThese pull request bindings record intended delivery, not a merge.\n")
	if set := work.DeliverySet; set == nil {
		out.WriteString("\nNone recorded.\n")
	} else {
		fmt.Fprintf(&out, "\n`delivers: %s` at work record revision %d, for version %d of the Verification document.\n", set.Delivers, set.RecordRevision, set.VerificationVersion)
		for _, pr := range set.PullRequests {
			fmt.Fprintf(&out, "\n- Pull request `%s#%d` is bound to task `%s`. Issue `%s` carries the pull request.", pr.Repo, pr.Number, pr.TaskID, pr.CarrierIssue)
		}
	}
	if len(work.SubOwnerOf) != 0 {
		out.WriteString("\n\n### Your sub-owner requests\n")
		for _, owned := range work.SubOwnerOf {
			fmt.Fprintf(&out, "\n- You are the sub-owner of task `%s` in parent issue `%s`, request `%s`.", owned.TaskID, owned.ParentIssue, owned.RequestID)
		}
		out.WriteString("\n\nFor each listed request, join the required parts and check the joined work against the child's verification. " +
			"After it passes, read `dispatch read --issue PARENT --json` for the listed parent issue. " +
			"Copy `last_seq` to `expected_revision` and copy `run_epoch` and `mode_epoch` into a JSON report file.\n\n" +
			"- Generate a new envelope `request_id` with `uuidgen`. Set `authority_epoch: null`, `work_round: 1` and `round_id: null`.\n" +
			"- Use the listed `session_request_id`, `session_attempt: null` and `outcome: \"pass\"`. Give a `summary` of the work and verification.\n" +
			"- In `evidence`, give `start_commit` and `end_commit` for the work you joined, and `link` to its verification. For document-only work, use null commits. Use `pull_requests: []` if there are no pull requests. For each pull request give `repo`, `number` and `head`.\n" +
			"- Set `attests` and `failed_tasks` to `[]`, and `rating` to null for this joined-work report.\n\n" +
			"Submit the file once with `dispatch work report --issue PARENT --file FILE`. Check for a recorded report with `late: false`. " +
			"If it is late, read your current assignment and tell the parent architect. Report a current pass only against a current request.")
	}
	return out.String()
}

func workInstructions(work Work) string {
	if work.Architect != nil {
		return architectInstructions(work.Architect)
	}
	if work.RuntimeHandle == "" {
		return ""
	}
	var out strings.Builder
	out.WriteString("## Your work\n\n")
	if work.Brief != nil {
		out.WriteString(*work.Brief)
	} else if work.TaskText != nil {
		out.WriteString(*work.TaskText)
	}
	if len(work.Inputs) > 0 {
		out.WriteString("\n\n### Inputs\n")
	}
	for _, input := range work.Inputs {
		var report engineevent.EngineRuntimeReportInput
		var check engineevent.EngineRuntimeCheckInput
		var fix engineevent.EngineRuntimeFixInput
		switch {
		case json.Unmarshal(input, &report) == nil && report.ReportID != "":
			fmt.Fprintf(&out, "\n- Report `%s`", report.ReportID)
			if report.EvidenceLink != nil {
				fmt.Fprintf(&out, ": %s", *report.EvidenceLink)
			}
		case json.Unmarshal(input, &check) == nil && check.CheckID != "":
			fmt.Fprintf(&out, "\n- Failing check `%s`: %s", check.CheckID, check.FailureLink)
		case json.Unmarshal(input, &fix) == nil && fix.RequestID != "":
			fmt.Fprintf(&out, "\n- Request `%s`", fix.RequestID)
		}
	}
	return out.String()
}
