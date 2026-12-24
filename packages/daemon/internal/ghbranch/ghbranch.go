package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func Create(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, base string, rules *leakguard.RuleSet) (err error) {
	defer func() { err = withRefusal(err) }()
	ref, err := refOf(ctx, repo, branch, rules)
	if err != nil {
		return err
	}
	var read struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(base), &read); err != nil {
		return fmt.Errorf("read refs/heads/%s of %s: %w", base, repo, err)
	}
	head := read.Object.SHA
	if head == "" {
		return fmt.Errorf("read refs/heads/%s of %s: %w", base, repo, errNoCommit)
	}
	return createRef(ctx, github, repo, ref, head)
}

func CreateAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, commit string, rules *leakguard.RuleSet) (err error) {
	defer func() { err = withRefusal(err) }()
	ref, err := refOf(ctx, repo, branch, rules)
	if err != nil {
		return err
	}
	if commit == "" {
		return fmt.Errorf("create %s on %s: %w", ref, repo, errNoCommit)
	}
	return createRef(ctx, github, repo, ref, commit)
}

func refOf(ctx context.Context, repo ghrepo.Repository, branch string, rules *leakguard.RuleSet) (string, error) {
	ref := "refs/heads/" + branch
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.RefRecord(ref)); err != nil {
			return "", fmt.Errorf("create a branch of %s: %w", repo, err)
		}
	}
	return ref, nil
}

func createRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, ref, commit string) error {
	err := github.Post(ctx, "/git/refs", map[string]string{"ref": ref, "sha": commit}, nil)
	if err == nil {
		return nil
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusUnprocessableEntity && alreadyExists(answer.Body) {
		return nil
	}
	return fmt.Errorf("create %s on %s at %s: %w", ref, repo, commit, err)
}

func DefaultBranch(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (string, error) {
	info, err := Read(ctx, github, repo)
	if err != nil {
		return "", err
	}
	return info.DefaultBranch, nil
}

type Repository struct {
	Name          ghrepo.Repository
	DefaultBranch string
}

func Read(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (Repository, error) {
	var info struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := github.Get(ctx, "", &info); err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if info.DefaultBranch == "" {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub named no default branch", repo)
	}
	name, err := ghrepo.Parse("GitHub's full_name of "+repo.String(), info.FullName)
	if err != nil {
		return Repository{}, err
	}
	return Repository{Name: name, DefaultBranch: info.DefaultBranch}, nil
}

func alreadyExists(body string) bool {
	var refusal struct {
		Message string `json:"message"`
	}
	return json.Unmarshal([]byte(body), &refusal) == nil && refusal.Message == "Reference already exists"
}
