package selection

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// Repository is what a selection asks git of a clone. The selection runs no program: the
// collector answers it (collect.SelectionGit), reading the clone with no transport, so a commit
// the clone lacks is an answer, never a fetch.
type Repository interface {
	// HasCommit says whether the clone holds commit.
	HasCommit(commit string) (bool, error)
	// Parents is commit's parents in order.
	Parents(commit string) ([]string, error)
	// OnFirstParents says whether commit is on the first-parent history of the branch's tip.
	OnFirstParents(branch, commit string) (bool, error)
	// MergeBase is the merge base of a and b, and false where they have none.
	MergeBase(a, b string) (string, bool, error)
	// MergeTree is the tree git merge-tree --write-tree writes for head merged onto base, and
	// whether the merge is clean.
	MergeTree(base, head string) (string, bool, error)
	// Tree is commit's tree.
	Tree(commit string) (string, error)
	// Blob is the blob at path in a tree or commit, and false where it holds none.
	Blob(treeish, path string) (string, bool, error)
	// Contents is a blob's bytes.
	Contents(blob string) ([]byte, error)
	// ListTree is the blob of each file directly in dir (a path ending in "/") of a tree or commit,
	// by its path, as git ls-tree lists them, and false where the clone holds no such tree or commit.
	ListTree(treeish, dir string) (map[string]string, bool, error)
	// ChangedPaths is git diff --no-renames --name-only from..to.
	ChangedPaths(from, to string) ([]string, error)
	// FirstParents is the branch's first-parent commits from since, inclusive, through the last
	// one dated at or before until, oldest first.
	FirstParents(branch, since string, until time.Time) ([]string, error)
	// CommitTree commits tree with parents, the message and the fixed identity at the time.
	CommitTree(tree string, parents []string, message string, at time.Time) (string, error)
	// ReverseApply commits onto with the change from..to taken back out of it, and false where
	// that change does not apply in reverse.
	ReverseApply(onto, from, to, message string, at time.Time) (string, bool, error)
}

// treeFiles reads workflow files from one tree of a clone: a candidate of a source-(4) proof,
// whose calls are read from the same tree.
type treeFiles struct {
	git  Repository
	tree string
}

func (f treeFiles) Workflow(_, path, _ string) ([]byte, error) {
	blob, held, err := f.git.Blob(f.tree, path)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, fmt.Errorf("the tree %s holds no %s", f.tree, path)
	}
	return f.git.Contents(blob)
}

// SourceFiles reads workflow files from the capacity input's immutable source files, each by its
// repository, revision and path, and names why one is unreadable.
type SourceFiles []raw.SourceFile

func (s SourceFiles) Workflow(repository, path, revision string) ([]byte, error) {
	for _, file := range s {
		if file.Repository != repository || file.Revision != revision || file.Path != path {
			continue
		}
		if file.Content == nil {
			return nil, fmt.Errorf("%s at %s is unreadable: %s", path, revision, file.Unavailable)
		}
		return []byte(*file.Content), nil
	}
	return nil, fmt.Errorf("the input holds no %s of %s at %s", path, repository, revision)
}

// Commit is a commit as GitHub's commit read gives it: its id, tree, parents in order and message.
type Commit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
	Message string   `json:"message"`
}

// ParseCommit reads GitHub's answer to GET /repos/<owner>/<name>/commits/<sha>.
func ParseCommit(body []byte) (Commit, error) {
	var answer struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
			Tree    struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		} `json:"commit"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Commit{}, err
	}
	if !isCommit(answer.SHA) || answer.Parents == nil {
		return Commit{}, errors.New("a commit read names no commit or no parents")
	}
	c := Commit{SHA: answer.SHA, Tree: answer.Commit.Tree.SHA, Message: answer.Commit.Message, Parents: []string{}}
	for _, p := range answer.Parents {
		if !isCommit(p.SHA) {
			return Commit{}, errors.New("a commit read names a parent by no whole commit")
		}
		c.Parents = append(c.Parents, p.SHA)
	}
	return c, nil
}
