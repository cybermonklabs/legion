package legionkit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// NoticeSight is what a notice on an issue may say of its pull requests. A notice is a comment, stored once for every reader of
// the issue, so it names a pull request only where each of them may know it.
type NoticeSight struct{ cut workflowstore.PullCut }

// ReadNoticeSight answers a read of the NoticeSight of workflow that asks the database once, at the first text that needs it.
// It asks of pulls too, which the workflow does not hold.
func ReadNoticeSight(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, pulls ...workflowstore.PullReference) func() (NoticeSight, error) {
	return sync.OnceValues(func() (NoticeSight, error) {
		reader, misses, err := everyReader(ctx, q, workflow.Project)
		if err != nil || !misses {
			return NoticeSight{}, err
		}
		return noticeSightOf(ctx, q, reader, workflow, pulls...)
	})
}

func everyReader(ctx context.Context, q store.Queryer, project string) (model.Viewer, bool, error) {
	reader, err := access.EveryReaderOf(ctx, q, project)
	if err != nil {
		return reader, false, err
	}
	misses, err := core.MissesProject(ctx, q, reader)
	return reader, misses, err
}

func noticeSightOf(ctx context.Context, q store.Queryer, reader model.Viewer, workflow *workflowstore.TaskWorkflow, pulls ...workflowstore.PullReference) (NoticeSight, error) {
	extra := make([]workflowstore.PullCutObservation, len(pulls))
	for i, pull := range pulls {
		extra[i].PullReference = pull
	}
	observations, err := workflow.ReadAnswerPullObservations(ctx, q, extra...)
	if err != nil {
		return NoticeSight{}, err
	}
	hidden, _, err := HiddenWorkflowPulls(ctx, q, reader, observations)
	return NoticeSight{cut: workflowstore.NewPullCut(hidden, observations, func(string) bool { return false })}, err
}

// Knows reports whether a text may tell of commit, and of what ran on it: a check, a job or its log.
func (sight NoticeSight) Knows(commit string) bool { return !sight.cut.HiddenCommit(commit) }

// Revision is the words that name commit in a notice, and none where the commit tells of a hidden pull request.
func (sight NoticeSight) Revision(commit string) string {
	if !sight.Knows(commit) {
		return ""
	}
	return fmt.Sprintf(" at revision `%s`", commit)
}

// Pulls is the addresses of pulls, each an owner/name#number, behind before, and nothing where one of them is hidden.
func (sight NoticeSight) Pulls(before string, pulls []string) string {
	for _, address := range pulls {
		if slices.ContainsFunc(pullsNamedIn(address), func(pull workflowstore.PullReference) bool { return !sight.Names(pull) }) {
			return ""
		}
	}
	return before + "`" + strings.Join(pulls, "`, `") + "`"
}

var namedPull = regexp.MustCompile(`(?i)(?:([a-z0-9][a-z0-9_.-]*/[a-z0-9_.-]+))?(?:#|/pull/)([0-9]+)`)

func pullsNamedIn(text string) []workflowstore.PullReference {
	var pulls []workflowstore.PullReference
	for _, match := range namedPull.FindAllStringSubmatch(text, -1) {
		if number, err := strconv.Atoi(match[2]); err == nil {
			pulls = append(pulls, workflowstore.PullReference{Repository: match[1], Number: number})
		}
	}
	return pulls
}

// Names reports whether a text may name a pull request.
func (sight NoticeSight) Names(pull workflowstore.PullReference) bool {
	return !sight.cut.Hidden(pull.Repository, pull.Number)
}
