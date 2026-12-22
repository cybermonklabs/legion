package plan

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// PullRequestRefusals is register_plan's refusal of the pull requests p's tasks name that this
// release cannot run (pullRequestReasons): one of a repository that is neither repo, the issue's,
// nor rename, repo's configured rename partner, which the issue's pod cannot read, and one that two
// or more tasks name, since one pull request binds to one task. Its kinds are its own, so
// register_plan joins its reasons to Refusals' and each kind stays bounded.
func PullRequestRefusals(p Plan, repo, rename string) []Refusal {
	var found reasons
	pullRequestReasons(p.Tasks, repo, rename, &found)
	return found.refusals()
}

// BoundPullRequestRefusals keeps a revision from reassigning a pull request even when it removes
// the task that holds it.
func BoundPullRequestRefusals(given, inForce Plan, renames ghrepo.Renames) []Refusal {
	type identity struct {
		repo   string
		number int64
	}
	keyOf := func(pull PullRequest) identity {
		repo := pull.Repo.String()
		if moved, ok := renames.MovedTo(pull.Repo); ok {
			repo = moved.String()
		}
		return identity{repo: strings.ToLower(repo), number: pull.Number}
	}
	var bound map[identity]string
	for _, task := range inForce.Tasks {
		if !task.PullRequest.IsZero() {
			if bound == nil {
				bound = make(map[identity]string)
			}
			bound[keyOf(task.PullRequest)] = task.ID
		}
	}
	if bound == nil {
		return nil
	}
	var found reasons
	for _, task := range given.Tasks {
		if task.PullRequest.IsZero() {
			continue
		}
		if holder, ok := bound[keyOf(task.PullRequest)]; ok && holder != task.ID {
			found.add(workBoundPullRequest, task.ID, func() string {
				return fmt.Sprintf("task %s names the pull request %s, which already belongs to task %s in the selected plan.",
					task.ID, quoted(task.PullRequest.String()), holder)
			})
		}
	}
	return found.refusals()
}

func pullRequestReasons(tasks []Task, repo, rename string, found *reasons) {
	type identity struct {
		repo   string
		number int64
	}
	type assignment struct {
		first int
		names []string
		count int
	}
	repoKey, renameKey := strings.ToLower(repo), strings.ToLower(rename)
	byPull := map[identity]assignment{}
	var shared []identity
	for at := range tasks {
		task := &tasks[at]
		if task.PullRequest.IsZero() {
			continue
		}
		named := strings.ToLower(task.PullRequest.Repo.String())
		if repoKey != "" && named != repoKey && named != renameKey {
			found.add(workOutsideRepository, task.ID, func() string {
				return fmt.Sprintf("task %s names the pull request %s of the repository %s, which is not the issue's, %s: the issue's pod reads only the issue's repositories.",
					task.ID, quoted(task.PullRequest.String()), quoted(task.PullRequest.Repo.String()), quoted(repo))
			})
		}
		if named == renameKey {
			named = repoKey
		}
		key := identity{repo: named, number: task.PullRequest.Number}
		a, seen := byPull[key]
		if !seen {
			byPull[key] = assignment{first: at, count: 1}
			continue
		}
		switch {
		case a.count == 1:
			shared = append(shared, key)
			a.names = []string{tasks[a.first].ID, task.ID}
		case a.count < MostReasons:
			a.names = append(a.names, task.ID)
		}
		a.count++
		byPull[key] = a
	}
	for _, key := range shared {
		a := byPull[key]
		first := &tasks[a.first]
		found.yet(workSharedPullRequest, first.ID, func() string {
			var names string
			if a.count <= MostReasons {
				names = wordList(a.names)
			} else {
				names = listedCount(a.names, a.count)
			}
			return fmt.Sprintf("tasks %s name the pull request %s: one pull request binds to one task, until a release in which several tasks share one branch.",
				names, quoted(first.PullRequest.String()))
		})
	}
}
