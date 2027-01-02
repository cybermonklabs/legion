package checks

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProjectSource is what a project reads from one repository. A nil part is one that it does not read.
type ProjectSource struct {
	Repo         string
	Architecture *model.ArchitectureSource
	Spec         *model.SpecSource
}

// SourceBranches is the branch of each part that a caller asks for, and nil for a part to take away.
type SourceBranches struct{ Architecture, Spec *string }

// ProjectSources is each source of project key, in the order of the repositories' names.
func ProjectSources(ctx context.Context, q core.Queryer, key string) ([]ProjectSource, error) {
	return joinedSources(ctx, q, `where project_key = $1`, key)
}

func projectSource(ctx context.Context, q core.Queryer, key, repo string) (ProjectSource, error) {
	held, err := joinedSources(ctx, q, `where project_key = $1 and repo = $2`, key, repo)
	if err != nil || len(held) == 0 {
		return ProjectSource{Repo: repo}, err
	}
	return held[0], nil
}

func joinedSources(ctx context.Context, q core.Queryer, clause string, args ...any) ([]ProjectSource, error) {
	architectures, err := querySources(ctx, q, clause, args...)
	if err != nil {
		return nil, err
	}
	specs, err := querySpecSources(ctx, q, clause, args...)
	if err != nil {
		return nil, err
	}
	sources := make([]ProjectSource, 0, len(architectures)+len(specs))
	for _, held := range architectures {
		sources = append(sources, ProjectSource{Repo: held.Repo, Architecture: &held})
	}
	for _, held := range specs {
		at := slices.IndexFunc(sources, func(source ProjectSource) bool { return source.Repo == held.Repo })
		if at < 0 {
			sources = append(sources, ProjectSource{Repo: held.Repo, Spec: &held})
			continue
		}
		sources[at].Spec = &held
	}
	slices.SortFunc(sources, func(a, b ProjectSource) int { return cmp.Compare(a.Repo, b.Repo) })
	return sources, nil
}

func (source ProjectSource) readsArchitectureFrom(branch string) bool {
	return source.Architecture != nil && source.Architecture.Enabled && source.Architecture.Branch == branch
}

func (source ProjectSource) readsSpecFrom(branch string) bool {
	return source.Spec != nil && source.Spec.Enabled && source.Spec.Branch == branch
}

func (wanted SourceBranches) trimmed() (SourceBranches, error) {
	if wanted.Architecture == nil && wanted.Spec == nil {
		return SourceBranches{}, core.Errorf(apicode.InvalidInput,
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
			return SourceBranches{}, apicode.RefuseInput(part.name, apicode.InvalidInput, "body.%s.branch: a branch is required", part.name)
		}
		*part.branch = &branch
	}
	return wanted, nil
}

type sourceCheck struct {
	source githubapp.Source
	head   string
}

// SetProjectSource makes wanted what project key reads from the repository owner/name. A part that has its branch
// already stays as it is, and GitHub answers for each other branch before anything is written.
func (s *Server) SetProjectSource(ctx context.Context, actor model.Actor, key, owner, name string, wanted SourceBranches) (ProjectSource, error) {
	owner, name, err := checkkit.ParseSourceRepo(owner + "/" + name)
	if err != nil {
		return ProjectSource{}, core.Errorf(apicode.InvalidInput, "path.repo: %s", err)
	}
	if wanted, err = wanted.trimmed(); err != nil {
		return ProjectSource{}, err
	}
	pool := s.StoreOf(ctx).Pool
	if _, err := s.LoadProject(ctx, pool, key); err != nil {
		return ProjectSource{}, err
	}
	repo := owner + "/" + name
	before, err := projectSource(ctx, pool, key, repo)
	if err != nil {
		return ProjectSource{}, err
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
			return ProjectSource{}, err
		}
	}
	if branch := wanted.Spec; branch != nil && !before.readsSpecFrom(*branch) {
		if err := check(*branch); err != nil {
			return ProjectSource{}, err
		}
	}

	tx, err := s.beginSourceWrite(ctx, key, repo)
	if err != nil {
		return ProjectSource{}, err
	}
	defer tx.Rollback(ctx)
	held, err := projectSource(ctx, tx, key, repo)
	if err != nil {
		return ProjectSource{}, err
	}
	var events []model.Event
	importOwed := false
	switch branch := wanted.Architecture; {
	case branch == nil && held.Architecture != nil:
		event, err := s.removeArchitectureSource(ctx, tx, actor, key, repo)
		if err != nil {
			return ProjectSource{}, err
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
			return ProjectSource{}, err
		}
		saved = shownSource(ctx, saved)
		held.Architecture, importOwed, events = &saved, !kept, append(events, event)
	}
	switch branch := wanted.Spec; {
	case branch == nil && held.Spec != nil:
		event, err := s.removeSpecSource(ctx, tx, actor, key, repo)
		if err != nil {
			return ProjectSource{}, err
		}
		held.Spec, events = nil, append(events, event)
	case branch != nil && !held.readsSpecFrom(*branch):
		saved, event, err := s.saveSpecSource(ctx, tx, actor, key, repo, *branch)
		if err != nil {
			return ProjectSource{}, err
		}
		saved.CreatedBy = core.VisibleActor(ctx, saved.Project, saved.CreatedBy)
		held.Spec, events = &saved, append(events, event)
	}
	if len(events) == 0 {
		return held, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return ProjectSource{}, err
	}
	s.Publish(ctx, events...)
	if importOwed {
		s.Deps.Architecture.Wake()
	}
	return held, nil
}

// RemoveProjectSource takes both parts of a source away from project key.
func (s *Server) RemoveProjectSource(ctx context.Context, actor model.Actor, key, owner, name string) error {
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
