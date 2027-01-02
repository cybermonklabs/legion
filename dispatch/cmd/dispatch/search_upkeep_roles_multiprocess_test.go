//go:build multiprocess

package main

import (
	"maps"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
)

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAWorkerDoesTheSearchUpkeepOfAnAPIProcess(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	upkeepExec(t, database, kepttriggers.DropSQL)
	settings := startAzureEmbeddingsFake(t).settings("embed-x")
	_, natsURL := multiprocessNATS(t)
	start := func(role string) *dispatchProcess {
		env := maps.Clone(settings)
		env["DISPATCH_ROLES"], env[blockIndexWakeSetting] = role, "1"
		p := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), dispatchOptions{
			NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
		})
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("%s (%s):\n%s", dispatchOutputHeading, role, p.Output.String())
			}
		})
		p.waitHealthy(t)
		return p
	}
	api, worker := start("api"), start("worker")
	upkeepWaitFor(t, database, "the worker to activate the search upkeep beside a process of the api role",
		`select activated_at is not null from search_upkeep_state where id`)
	signalled := time.Now()
	if err := worker.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the worker: %v", err)
	}
	worker.waitPromptExit(t, signalled)

	api.createProject(t, "SPLIT", "Split roles")
	key, _ := api.createIssueIn(t, "SPLIT", "An issue the API process writes", "Its specification.")
	comment := api.mention(t, key, "A comment the API process writes.")
	const vectors = `(select count(*) from embeddings where embedding is not null and ((kind = 'issue' and id = $1) or (kind = 'comment_block' and split_part(id, '#', 1) = $2)))`
	marks := `(select count(*) from search_upkeep_marks where source = any($1))`
	if !upkeepSQLBool(t, database, `select `+marks+` > 0`, upkeep.OwnSources) {
		t.Error("no mark of the API process's writes waits for a worker")
	}
	assertUpkeepRoutes(t, database, upkeepCoverageSource(t), api)

	worker = start("worker")
	waitForBlockIndex(t, database, "the new worker to index the comment and embed it with the issue", `select `+vectors+` = 2`, key, "comment/"+comment)
	upkeepWaitFor(t, database, "the new worker to apply every mark", `select `+marks+` = 0`, upkeep.OwnSources)
	assertUpkeepRoutes(t, database, upkeepCoverageSource(t), api)
	api.awaitLinesQueuedSoFar(t)
	for _, line := range []lineWant{embeddingQueueLaunchLine, queueHoldLine} {
		worker.awaitLoggedLine(t, line)
		if api.loggedLine(line) {
			t.Errorf("the api process logged %s %d times, want the worker alone to embed", line, len(api.linesMatching(line)))
		}
	}
	if jobs := roleLogFields(t, api, roleJobsLog)["jobs"]; strings.Contains(jobs, "upkeep") || strings.Contains(jobs, "embedding") {
		t.Errorf("the api process started the jobs %s, want neither search upkeep nor the embedding queue", jobs)
	}
}
