package checks

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type heldSource struct {
	Repo         string
	Architecture *model.ArchitectureSource
	Spec         *model.SpecSource
}

type sourceBranches struct{ Architecture, Spec *string }

// ProjectSources is each source of project key, in the order of the repositories' names.
func ProjectSources(ctx context.Context, q core.Queryer, key string) ([]projects.Source, error) {
	held, err := joinedSources(ctx, q, `where project_key = $1`, key)
	if err != nil {
		return nil, err
	}
	sources := make([]projects.Source, 0, len(held))
	for _, source := range held {
		sources = append(sources, sourceAnswer(source))
	}
	return sources, nil
}

func projectSource(ctx context.Context, q core.Queryer, key, repo string) (heldSource, error) {
	held, err := joinedSources(ctx, q, `where project_key = $1 and repo = $2`, key, repo)
	if err != nil || len(held) == 0 {
		return heldSource{Repo: repo}, err
	}
	return held[0], nil
}

func joinedSources(ctx context.Context, q core.Queryer, clause string, args ...any) ([]heldSource, error) {
	architectures, err := querySources(ctx, q, clause, args...)
	if err != nil {
		return nil, err
	}
	specs, err := querySpecSources(ctx, q, clause, args...)
	if err != nil {
		return nil, err
	}
	sources := make([]heldSource, 0, len(architectures)+len(specs))
	for _, held := range architectures {
		sources = append(sources, heldSource{Repo: held.Repo, Architecture: &held})
	}
	for _, held := range specs {
		at := slices.IndexFunc(sources, func(source heldSource) bool { return source.Repo == held.Repo })
		if at < 0 {
			sources = append(sources, heldSource{Repo: held.Repo, Spec: &held})
			continue
		}
		sources[at].Spec = &held
	}
	slices.SortFunc(sources, func(a, b heldSource) int { return cmp.Compare(a.Repo, b.Repo) })
	return sources, nil
}

func (source heldSource) readsArchitectureFrom(branch string) bool {
	return source.Architecture != nil && source.Architecture.Enabled && source.Architecture.Branch == branch
}

func (source heldSource) readsSpecFrom(branch string) bool {
	return source.Spec != nil && source.Spec.Enabled && source.Spec.Branch == branch
}

func (wanted sourceBranches) trimmed() (sourceBranches, error) {
	if wanted.Architecture == nil && wanted.Spec == nil {
		return sourceBranches{}, core.Errorf(apicode.InvalidInput,
			"body.architecture, body.spec: both are null, and a source reads at least one; DELETE takes the source away")
	}
	for _, part := range []struct {
		name   string
		branch **string
	}{{"architecture", &wanted.Architecture}, {"spec", &wanted.Spec}} {
		if *part.branch == nil {
			continue
		}
		branch := strings.TrimSpace(**part.branch)
		if branch == "" {
			return sourceBranches{}, apicode.RefuseInput(part.name, apicode.InvalidInput, "body.%s.branch: a branch is required", part.name)
		}
		*part.branch = &branch
	}
	return wanted, nil
}

type sourceCheck struct {
	source githubapp.Source
	head   string
}

func (s *Server) setProjectSource(ctx context.Context, actor model.Actor, key, owner, name string, wanted sourceBranches) (heldSource, error) {
	owner, name, err := checkkit.ParseSourceRepo(owner + "/" + name)
	if err != nil {
		return heldSource{}, core.Errorf(apicode.InvalidInput, "path.repo: %s", err)
	}
	if wanted, err = wanted.trimmed(); err != nil {
		return heldSource{}, err
	}
	pool := s.StoreOf(ctx).Pool
	if _, err := s.LoadProject(ctx, pool, key); err != nil {
		return heldSource{}, err
	}
	repo := owner + "/" + name
	before, err := projectSource(ctx, pool, key, repo)
	if err != nil {
		return heldSource{}, err
	}
	checks := map[string]sourceCheck{}
	check := func(branch string) error {
		if _, asked := checks[branch]; asked {
			return nil
		}
		source, head, err := s.CheckSourceAccess(ctx, core.ApiV2, owner, name, branch)
		checks[branch] = sourceCheck{source, head}
		return err
	}
	if branch := wanted.Architecture; branch != nil && !before.readsArchitectureFrom(*branch) {
		if err := check(*branch); err != nil {
			return heldSource{}, err
		}
	}
	if branch := wanted.Spec; branch != nil && !before.readsSpecFrom(*branch) {
		if err := check(*branch); err != nil {
			return heldSource{}, err
		}
	}

	tx, err := s.beginSourceWrite(ctx, key, repo)
	if err != nil {
		return heldSource{}, err
	}
	defer tx.Rollback(ctx)
	held, err := projectSource(ctx, tx, key, repo)
	if err != nil {
		return heldSource{}, err
	}
	var events []model.Event
	importOwed := false
	switch branch := wanted.Architecture; {
	case branch == nil && held.Architecture != nil:
		event, err := s.removeArchitectureSource(ctx, tx, actor, key, repo)
		if err != nil {
			return heldSource{}, err
		}
		held.Architecture, events = nil, append(events, event)
	case branch != nil && !held.readsArchitectureFrom(*branch):
		checked, asked := checks[*branch]
		if !asked {
			// Another write changed the part after the first read, which found this branch proven by this installation.
			checked.source.InstallationID = before.Architecture.InstallationID
		}
		saved, event, kept, err := s.saveArchitectureSource(ctx, tx, actor, key, repo, *branch, checked.source, checked.head)
		if err != nil {
			return heldSource{}, err
		}
		saved = shownSource(ctx, saved)
		held.Architecture, importOwed, events = &saved, !kept, append(events, event)
	}
	switch branch := wanted.Spec; {
	case branch == nil && held.Spec != nil:
		event, err := s.removeSpecSource(ctx, tx, actor, key, repo)
		if err != nil {
			return heldSource{}, err
		}
		held.Spec, events = nil, append(events, event)
	case branch != nil && !held.readsSpecFrom(*branch):
		saved, event, err := s.saveSpecSource(ctx, tx, actor, key, repo, *branch)
		if err != nil {
			return heldSource{}, err
		}
		saved.CreatedBy = core.VisibleActor(ctx, saved.Project, saved.CreatedBy)
		held.Spec, events = &saved, append(events, event)
	}
	if len(events) == 0 {
		return held, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return heldSource{}, err
	}
	s.Publish(ctx, events...)
	if importOwed {
		s.Deps.Architecture.Wake()
	}
	return held, nil
}

func (s *Server) removeProjectSource(ctx context.Context, actor model.Actor, key, owner, name string) error {
	owner, name, err := checkkit.ParseSourceRepo(owner + "/" + name)
	if err != nil {
		return core.Errorf(apicode.InvalidInput, "path.repo: %s", err)
	}
	repo := owner + "/" + name
	tx, err := s.beginSourceWrite(ctx, key, repo)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := s.LoadProject(ctx, tx, key); err != nil {
		return err
	}
	var events []model.Event
	for _, remove := range []func(context.Context, pgx.Tx, model.Actor, string, string) (model.Event, error){
		s.removeArchitectureSource, s.removeSpecSource,
	} {
		event, err := remove(ctx, tx, actor, key, repo)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		events = append(events, event)
	}
	if len(events) == 0 {
		return core.Errorf(apicode.SourceNotFound, "no source from %s configured for %s", repo, key)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, events...)
	return nil
}
