package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var keyedAgentsPlan = tasksPlan{order: []string{"c", "d", "a", "x", "y", "e"},
	needs: map[string][]string{"c": nil, "d": {"c"}, "a": nil, "x": nil, "y": nil, "e": {"a", "d", "x", "y"}},
	steps: map[string]string{"c": "implementer:cd reviewer:r", "d": "implementer:cd reviewer:r", "a": "implementer reviewer",
		"x": "implementer:k reviewer", "y": "implementer:k reviewer", "e": "implementer input-check"}}

func (r *tasksRig) took(task string, at phase.Phase) int {
	count := 0
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			count++
		}
	}
	return count
}

func (r *tasksRig) stepOf(task string, at phase.Phase, nth int) walkedStep {
	r.t.Helper()
	seen := 0
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			if seen++; seen == nth {
				return step
			}
		}
	}
	r.t.Fatalf("the walk took %d steps of task %s in %s, want at least %d. The steps taken: %v", seen, task, at, nth, r.walkedLines())
	return walkedStep{}
}

func (r *tasksRig) indexOf(step walkedStep) int {
	return slices.IndexFunc(r.walked, func(taken walkedStep) bool {
		return taken.task == step.task && taken.phase == step.phase && taken.place == step.place && taken.token == step.token
	})
}

func (r *tasksRig) walkedLines() []string {
	lines := make([]string, len(r.walked))
	for i, step := range r.walked {
		lines[i] = fmt.Sprintf("task %s %s step %d by %s in %s", step.task, step.phase, step.place, step.token, step.session)
	}
	return lines
}

func (r *tasksRig) branchesOfTasks() map[string]string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, branch from plan_tasks where issue = $1
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key)
	if err != nil {
		r.t.Fatalf("read the branches of the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	branches := map[string]string{}
	for rows.Next() {
		var task, branch string
		if err := rows.Scan(&task, &branch); err != nil {
			r.t.Fatal(err)
		}
		branches[task] = record.PlanTask{Task: task, Branch: branch}.BranchOf(r.key)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return branches
}

func (r *tasksRig) loseSession(c *stepClaimant) {
	r.t.Helper()
	if err := os.Remove(r.local(c.issue, sessionFile(c.session))); err != nil {
		r.t.Fatalf("delete the session file of %s: %v", c.token, err)
	}
	r.ended[c.token] = true
	r.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
	c.closeConn()
}

func (r *tasksRig) lostSessionNotices(session string) []record.Notice {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	var told []record.Notice
	read := func() []record.Notice {
		var notices []record.Notice
		for _, published := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				r.t.Fatalf("decode the notice payload %q: %v", published.Payload, err)
			}
			if notice.Kind == "session-lost" && strings.Contains(notice.Reason, session) {
				notices = append(notices, notice)
			}
		}
		return notices
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		told = read()
		return len(told) > 0
	}) {
		r.t.Fatalf("within %s the owner of %s was told no notice of the kind session-lost that names %s; its topic %s holds %+v",
			stepRecordsWait, r.key, session, topic, r.notices.acceptedOn(topic))
	}
	return told
}
