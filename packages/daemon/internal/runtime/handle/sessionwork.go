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
	out.WriteString("### Open obligations\n\nUse the owed item IDs in `obligation_ids` or `defer` in your `dispatch work decide` file.\n")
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
		fmt.Fprintf(&out, "\nDelivery type `%s` at work record revision %d, for version %d of the Verification document.\n", set.Delivers, set.RecordRevision, set.VerificationVersion)
		for _, pr := range set.PullRequests {
			fmt.Fprintf(&out, "\n- Pull request `%s#%d` is bound to task `%s` and recorded under issue `%s` (`carrier_issue`).", pr.Repo, pr.Number, pr.TaskID, pr.CarrierIssue)
		}
	}
	if len(work.SubOwnerOf) != 0 {
		out.WriteString("\n\n### Your sub-owner requests\n")
		for _, owned := range work.SubOwnerOf {
			fmt.Fprintf(&out, "\n- `parent_issue`: `%s`; `task_id`: `%s`; `session_request_id`: `%s`.", owned.ParentIssue, owned.TaskID, owned.RequestID)
		}
		out.WriteString("\n\nFor each row above, verify the child's joined work before reporting a pass. " +
			"Use the check requirements in the approved Verification document of your child issue.\n\n" +
			"Read `dispatch read --issue PARENT --json` for the row's `parent_issue`. " +
			"Copy `last_seq` to `expected_revision`. Copy `run_epoch` and `mode_epoch` to the top level of the JSON report.\n\n" +
			"- Set top-level `request_id` to a new ID from `uuidgen`. Read your child issue's work record with `dispatch work read --issue KEY`. Copy its integer `authority_epoch`. Set `work_round: 1` and `round_id: null`.\n" +
			"- Copy the row's `session_request_id`. Set `session_attempt: null`, `outcome: \"pass\"`, and `summary` to what passed.\n" +
			"- In `evidence`, set `start_commit` to the starting revision and `end_commit` to the tested joined revision. Use null commits for document-only work. " +
			"Link the test run as `link`. For each pull request use `repo` in `owner/repo` form, `number`, and the tested `head`. Use `pull_requests: []` if there are none.\n" +
			"- Set `attests` and `failed_tasks` to `[]`, and `rating` to null.\n\n" +
			"Submit the file with `dispatch work report --issue PARENT --file FILE`. The receipt must report `late: false`. " +
			"If it reports `late: true`, read `sub_owner_of` with `dispatch work read --issue KEY` before you report again. " +
			"Tell the parent architect about the late receipt. Find its session in `claim.actor.id` from `dispatch read --issue PARENT --json` and use `envoy_send`.")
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
