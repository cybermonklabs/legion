package runtime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
)

var ErrRoleUnavailable = errors.New("role_unavailable")
var ErrStaleHandle = handle.ErrStale

type SessionWork struct {
	Resolver *handle.Resolver
	Prompts  *prompts.Composer
	Models   []string
}

func (s SessionWork) Resolve(ctx context.Context, spec *SpawnSpec) (handle.Work, error) {
	if spec.Session.RuntimeHandle == "" {
		return handle.Work{}, nil
	}
	if s.Resolver == nil {
		return handle.Work{}, errors.New("set dispatch.runtime_token_file for runtime handle reads")
	}
	work, err := s.Resolver.Resolve(ctx, spec.Session)
	if err != nil {
		return handle.Work{}, err
	}
	if work.Checkout != nil {
		repo, err := ghrepo.Parse("runtime checkout repository", work.Checkout.Repo)
		if err != nil {
			return handle.Work{}, fmt.Errorf("read runtime checkout: %w", err)
		}
		spec.Repository = repo
	}
	return work, nil
}

func (s SessionWork) Compose(ctx context.Context, spec *SpawnSpec, work handle.Work, workspace string) error {
	start := spec.Session
	if start.Mode != "a2" && start.RuntimeHandle == "" {
		return nil
	}
	composer := s.Prompts.ForMode(start.Mode)
	role := spec.Role
	if start.Role != "" {
		role = claim.Role(start.Role)
	}
	var overlay prompts.RepositoryRole
	if work.Checkout != nil && work.Checkout.Base != nil && workspace != "" {
		var err error
		overlay, err = roleAtBase(ctx, workspace, *work.Checkout.Base, string(role))
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrRoleUnavailable, role, err)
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
			return fmt.Errorf("%w: the requested model is not listed for %s", ErrRoleUnavailable, role)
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
			return fmt.Errorf("%w: unknown type for %s", ErrRoleUnavailable, role)
		}
	}
	parts, err := compose(role, claim.IsTreeRoot(spec.Issue, spec.Tree))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRoleUnavailable, err)
	}
	spec.Prompt.RolePromptPaths = parts.RolePromptPaths
	spec.Prompt.RepositoryRole = overlay.Text
	spec.Prompt.Work = workInstructions(work)
	return nil
}

func roleAtBase(ctx context.Context, workspace, base, role string) (prompts.RepositoryRole, error) {
	if base == "" {
		return prompts.RepositoryRole{}, nil
	}
	ref := base
	if _, err := hex.DecodeString(base); err != nil || len(base) != 40 && len(base) != 64 {
		ref = "refs/remotes/origin/" + strings.TrimPrefix(base, "refs/heads/")
	}
	git := func(args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, "git", args...)
		command.Dir = workspace
		return command.Output()
	}
	commit, err := git("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return prompts.RepositoryRole{}, fmt.Errorf("read checkout base %q: %w", base, err)
	}
	id := strings.TrimSpace(string(commit))
	path := ".legion/roles/" + role + ".md"
	match, err := git("ls-tree", "--full-tree", "--name-only", id, "--", path)
	if err != nil || len(match) == 0 {
		return prompts.RepositoryRole{}, err
	}
	body, err := git("show", id+":"+path)
	if err != nil {
		return prompts.RepositoryRole{}, err
	}
	return prompts.ParseRepositoryRole(string(body))
}

func workInstructions(work handle.Work) string {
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
