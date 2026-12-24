package handle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type DefaultBranchReader func(context.Context, ghrepo.Repository) (string, error)

type SessionWork struct {
	Resolver          *Resolver
	Prompts           *prompts.Composer
	ReadRole          RoleReader
	ReadDefaultBranch DefaultBranchReader
}

func NewSessionWork(dispatchURL, tokenFile string, composer *prompts.Composer) SessionWork {
	return SessionWork{Resolver: New(dispatchURL, tokenFile), Prompts: composer}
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
		repo, err := CheckoutRepository(work)
		if err != nil {
			return Work{}, err
		}
		if s.ReadDefaultBranch != nil {
			if spec.DefaultBranch, err = s.ReadDefaultBranch(ctx, repo); err != nil {
				return Work{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
			}
		}
		spec.Repository = repo
	}
	if spec.Session.Mode == "a2" && work.ReviewRound != nil {
		spec.Session.ReviewRoundID = work.ReviewRound.RoundID
	}
	return work, nil
}

func CheckoutRepository(work Work) (ghrepo.Repository, error) {
	repo, err := ghrepo.Parse("runtime checkout repository", work.Checkout.Repo)
	if err != nil {
		return ghrepo.Repository{}, fmt.Errorf("read runtime checkout: %w", err)
	}
	return repo, nil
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
			return errors.New("no configured role overlay reader")
		}
		text, err := s.ReadRole(ctx, spec.Repository, *work.Checkout.Base, string(role))
		if err != nil {
			return err
		}
		overlay, err = prompts.ParseRepositoryRole(text)
		if err != nil {
			return fmt.Errorf("read repository role %s: %w", role, err)
		}
	}
	compose := composer.Compose
	if overlay.Mode == prompts.Replace {
		compose = composer.WorkingWithLegion
	}
	parts, err := compose(role, claim.IsTreeRoot(spec.Issue, spec.Tree))
	if err != nil {
		return err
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
	writeCheckout(&out, work)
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

func writeCheckout(out *strings.Builder, work Work) {
	c := Checkout(work)
	if c.Ref == "" {
		return
	}
	out.WriteString("\n\n### Checkout\n\n")
	if c.Commit != "" {
		fmt.Fprintf(out, "- Commit `%s` of `%s`", c.Commit, c.Ref)
	} else {
		fmt.Fprintf(out, "- The tip of `%s` when this session started", c.Ref)
	}
	fmt.Fprintf(out, ", pinned in the issue's Git store as `%s`.", c.TargetRef())
	if c.Base != "" {
		fmt.Fprintf(out, "\n- Base `%s`, pinned as `refs/legion/base/%s`.", c.Base, c.RequestID)
	}
	if c.CopyKey != "" {
		fmt.Fprintf(out, "\n- A working copy of its own, keyed `%s`, checked out at that commit.", c.CopyKey)
	} else {
		out.WriteString("\n- The issue's shared working copy, which other sessions also use. Its checkout does not move to this commit.")
	}
}
