package githubbody_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/listenerwire"
)

// recordedBody is octokit's example name (scripts/fixtures/github/recorded) as GitHub sent it, and
// the same body decoded into a map, the oracle each view is held to.
func recordedBody(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return raw, fields
}

// field is the string or number at path in a decoded body, as its JSON text, "null" for null.
func field(t *testing.T, fields map[string]any, path ...string) string {
	t.Helper()
	var at any = fields
	for _, key := range path {
		object, ok := at.(map[string]any)
		if !ok {
			t.Fatalf("%v: %v is no object", path, at)
		}
		at = object[key]
	}
	encoded, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func text(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// PullRequestOf reads every field a reader of a pull request stores, from octokit's synchronize and
// closed examples, as the body names them: the pushed heads, the head and base, the state, the
// counts the merge window keys a head's files by, the labels by name and the times. Mutant: labels
// decoded as strings, which fails on the examples' label objects.
func TestPullRequestOfReadsEveryFieldDispatchStores(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pull_request-synchronize.json", "pull_request-closed.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, want := recordedBody(t, name)
			event, err := githubbody.PullRequestOf(githubbody.Body{Event: "pull_request", Raw: raw})
			if err != nil {
				t.Fatalf("PullRequestOf: %v", err)
			}
			pr := event.PullRequest
			for _, row := range []struct {
				name string
				got  any
				path []string
			}{
				{"action", event.Action, []string{"action"}},
				{"before", nilEmpty(event.Before), []string{"before"}},
				{"after", nilEmpty(event.After), []string{"after"}},
				{"number", event.Number, []string{"number"}},
				{"sender", event.Sender.Login, []string{"sender", "login"}},
				{"repository", event.Repository.FullName, []string{"repository", "full_name"}},
				{"pull number", pr.Number, []string{"pull_request", "number"}},
				{"title", pr.Title, []string{"pull_request", "title"}},
				{"html_url", pr.HTMLURL, []string{"pull_request", "html_url"}},
				{"state", pr.State, []string{"pull_request", "state"}},
				{"draft", pr.Draft, []string{"pull_request", "draft"}},
				{"merged", pr.Merged, []string{"pull_request", "merged"}},
				{"user", pr.User.Login, []string{"pull_request", "user", "login"}},
				{"merge_commit_sha", pr.MergeCommitSHA, []string{"pull_request", "merge_commit_sha"}},
				{"additions", pr.Additions, []string{"pull_request", "additions"}},
				{"deletions", pr.Deletions, []string{"pull_request", "deletions"}},
				{"changed_files", pr.ChangedFiles, []string{"pull_request", "changed_files"}},
				{"head ref", pr.Head.Ref, []string{"pull_request", "head", "ref"}},
				{"head sha", pr.Head.SHA, []string{"pull_request", "head", "sha"}},
				{"head repository", pr.Head.Repo.FullName, []string{"pull_request", "head", "repo", "full_name"}},
				{"base ref", pr.Base.Ref, []string{"pull_request", "base", "ref"}},
				{"base sha", pr.Base.SHA, []string{"pull_request", "base", "sha"}},
				{"base repository", pr.Base.Repo.FullName, []string{"pull_request", "base", "repo", "full_name"}},
			} {
				if got, want := text(t, row.got), field(t, want, row.path...); got != want {
					t.Errorf("%s = %s, want %s", row.name, got, want)
				}
			}
			for _, row := range []struct {
				name string
				got  *time.Time
				path []string
			}{
				{"updated_at", pr.UpdatedAt, []string{"pull_request", "updated_at"}},
				{"closed_at", pr.ClosedAt, []string{"pull_request", "closed_at"}},
				{"merged_at", pr.MergedAt, []string{"pull_request", "merged_at"}},
			} {
				got := "null"
				if row.got != nil {
					got = text(t, row.got.UTC().Format(time.RFC3339))
				}
				if want := field(t, want, row.path...); got != want {
					t.Errorf("%s = %s, want %s", row.name, got, want)
				}
			}
			var labels []string
			for _, label := range pr.Labels {
				labels = append(labels, label.Name)
			}
			if !slices.Equal(labels, []string{"bug"}) {
				t.Errorf("labels = %v, want the example's bug", labels)
			}
		})
	}
}

// nilEmpty is s, or nil where it is empty, as a body that names no such key is read.
func nilEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ReviewOf reads a review's identity, state, commit, time and author and the pull request it names,
// from octokit's submitted example. Mutant: the commit taken from the pull request's head, which the
// head-moved row (review.commit_id is not the head) fails.
func TestReviewOfReadsTheReviewAndItsPullRequest(t *testing.T) {
	t.Parallel()
	raw, fields := recordedBody(t, "pull_request_review-submitted.json")
	review := fields["review"].(map[string]any)
	review["commit_id"] = "0123456789abcdef0123456789abcdef01234567"
	moved, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		raw  []byte
	}{{"as recorded", raw}, {"head moved", moved}} {
		t.Run(row.name, func(t *testing.T) {
			_, want := recordedBodyOf(t, row.raw)
			event, err := githubbody.ReviewOf(githubbody.Body{Event: "pull_request_review", Raw: row.raw})
			if err != nil {
				t.Fatalf("ReviewOf: %v", err)
			}
			for _, check := range []struct {
				name string
				got  any
				path []string
			}{
				{"action", event.Action, []string{"action"}},
				{"id", event.Review.ID, []string{"review", "id"}},
				{"state", event.Review.State, []string{"review", "state"}},
				{"commit", event.Review.CommitID, []string{"review", "commit_id"}},
				{"author", event.Review.User.Login, []string{"review", "user", "login"}},
				{"html_url", event.Review.HTMLURL, []string{"review", "html_url"}},
				{"number", event.PullRequest.Number, []string{"pull_request", "number"}},
				{"head", event.PullRequest.Head.SHA, []string{"pull_request", "head", "sha"}},
				{"repository", event.Repository.FullName, []string{"repository", "full_name"}},
			} {
				if got, want := text(t, check.got), field(t, want, check.path...); got != want {
					t.Errorf("%s = %s, want %s", check.name, got, want)
				}
			}
			if event.Review.SubmittedAt == nil || text(t, event.Review.SubmittedAt.UTC().Format(time.RFC3339)) != field(t, want, "review", "submitted_at") {
				t.Errorf("submitted_at = %v, want %s", event.Review.SubmittedAt, field(t, want, "review", "submitted_at"))
			}
		})
	}
}

func recordedBodyOf(t *testing.T, raw []byte) ([]byte, map[string]any) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return raw, fields
}

// PushOf reads a push to a branch: its ref, the heads it moved between, whether it was forced, the
// repository's default branch and its commits whole, as the merge window reads them for the base
// and its CODEOWNERS file. The body is octokit's push example made a branch push with two commits.
// Mutant: before read from head_commit.id, which this body names apart.
func TestPushOfReadsABranchPush(t *testing.T) {
	t.Parallel()
	_, fields := recordedBody(t, "push.json")
	fields["ref"] = "refs/heads/master"
	fields["before"] = "1111111111111111111111111111111111111111"
	fields["after"] = "3333333333333333333333333333333333333333"
	fields["deleted"] = false
	fields["forced"] = true
	fields["head_commit"] = map[string]any{"id": "3333333333333333333333333333333333333333", "message": "change the owners\n\nbody"}
	fields["commits"] = []any{
		map[string]any{"id": "2222222222222222222222222222222222222222", "added": []any{"a.go"}, "removed": []any{}, "modified": []any{}},
		map[string]any{"id": "3333333333333333333333333333333333333333", "added": []any{}, "removed": []any{}, "modified": []any{".github/CODEOWNERS"}},
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	event, err := githubbody.PushOf(githubbody.Body{Event: "push", Raw: raw})
	if err != nil {
		t.Fatalf("PushOf: %v", err)
	}
	if event.Ref != "refs/heads/master" || event.Before != "1111111111111111111111111111111111111111" ||
		event.After != "3333333333333333333333333333333333333333" || !event.Forced {
		t.Errorf("push = %s %s..%s forced %t, want refs/heads/master 1111…..3333… forced", event.Ref, event.Before, event.After, event.Forced)
	}
	if got, want := event.Repository.DefaultBranch, fields["repository"].(map[string]any)["default_branch"]; got != want {
		t.Errorf("default branch = %q, want %v", got, want)
	}
	if got, want := event.Repository.FullName, fields["repository"].(map[string]any)["full_name"]; got != want {
		t.Errorf("repository = %q, want %v", got, want)
	}
	if event.HeadCommit == nil || event.HeadCommit.Message != "change the owners\n\nbody" {
		t.Errorf("head commit = %+v, want its message", event.HeadCommit)
	}
	if len(event.Commits) != 2 {
		t.Fatalf("commits = %d, want 2", len(event.Commits))
	}
	if string(event.Repository.PushedAt) != "1557933657" {
		t.Errorf("pushed_at = %s, want the example's 1557933657", event.Repository.PushedAt)
	}
}

// Each view answers ErrOmitted for a marker, which names the object and no fact of it, and refuses
// a body of another event.
func TestAViewOfAMarkerIsOmittedAndOfAnotherEventRefused(t *testing.T) {
	t.Parallel()
	marker := &listenerwire.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", Event: "pull_request", Delivery: "d", Repository: "acme/widgets"}
	views := map[string]func(githubbody.Body) error{
		"pull_request": func(b githubbody.Body) error { _, err := githubbody.PullRequestOf(b); return err },
		"pull_request_review": func(b githubbody.Body) error {
			_, err := githubbody.ReviewOf(b)
			return err
		},
		"push": func(b githubbody.Body) error { _, err := githubbody.PushOf(b); return err },
	}
	for event, view := range views {
		if err := view(githubbody.Body{Event: event, Omitted: marker}); !errors.Is(err, githubbody.ErrOmitted) {
			t.Errorf("%s of a marker: %v, want ErrOmitted", event, err)
		}
		if err := view(githubbody.Body{Event: "issues", Raw: []byte(`{}`)}); err == nil {
			t.Errorf("%s of an issues body: no error", event)
		}
	}
}
