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
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type SessionWork struct {
	Resolver *Resolver
	Prompts  *prompts.Composer
	Models   []string
	ReadRole RoleReader
}

func NewSessionWork(dispatchURL, tokenFile string, composer *prompts.Composer, models []string) SessionWork {
	return SessionWork{Resolver: New(dispatchURL, tokenFile), Prompts: composer, Models: models}
}

func (s SessionWork) Resolve(ctx context.Context, spec *runtime.SpawnSpec) (Work, error) {
	if spec.Session.RuntimeHandle == "" {
		return Work{}, nil
	}
	if s.Resolver == nil {
		return Work{}, errors.New("set dispatch.runtime_token_file for runtime handle reads")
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

func Checkout(work Work) workspace.Checkout {
	if work.Checkout == nil {
		return workspace.Checkout{}
	}
	value := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	c := work.Checkout
	return workspace.Checkout{Ref: c.Ref, Commit: value(c.Commit), Base: value(c.Base), CopyKey: value(c.CopyKey), RequestID: work.RequestID}
}

func (s SessionWork) Compose(ctx context.Context, spec *runtime.SpawnSpec, work Work) error {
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
	parts, err := compose(role, claim.IsTreeRoot(spec.Issue, spec.Tree))
	if err != nil {
		return fmt.Errorf("%w: %v", runtime.ErrRoleUnavailable, err)
	}
	spec.Prompt.RolePromptPaths = parts.RolePromptPaths
	spec.Prompt.RepositoryRole = overlay.Text
	spec.Prompt.Work = workInstructions(work)
	return nil
}

func workInstructions(work Work) string {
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
