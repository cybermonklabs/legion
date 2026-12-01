package api

//ci:builds packages/envoy ./cmd/dispatch blockTypeSupertagBoot builds envoy-dispatch, which TestTheTupleArmReadsABlocksTypeFromItsNode boots over four databases for the boot step of R26 of the issue-tree spec
//ci:reads packages/envoy/internal/dispatch/**/*.go !**/*_test.go blockTypeSupertagScan walks internal/dispatch and reads every non-test file as text

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blockTypeSupertagCommit is the commit the test stamps the envoy-dispatch it boots with, and
// blockTypeSupertagEarlier the commit of the announcement it writes first, so that announcement is
// the newest one that names another commit than the booting build's.
const (
	blockTypeSupertagCommit  = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	blockTypeSupertagEarlier = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

// blockTypeSupertagCapability is the capability a build lists that moves the two reads of a
// block's type onto its node (processes.Capabilities), which its announcement lists beside the
// tuple kinds.
const blockTypeSupertagCapability = "typed_block_supertags"

// blockTypeSupertagIssue is one issue of a database the test seeds: a criterion, a requirement
// whose serves names that criterion, and a check whose serves names that requirement, by node
// address and by the ref a reader names the block with.
type blockTypeSupertagIssue struct {
	key                           string
	criterion, requirement, check string
	requirementRef, checkRef      string
}

// blockTypeSupertagPointer is one serves pointer of the issue: the block it leaves, as a node and
// as a ref, and the node it points at.
type blockTypeSupertagPointer struct {
	from, fromRef, to string
}

func (i blockTypeSupertagIssue) pointers() []blockTypeSupertagPointer {
	return []blockTypeSupertagPointer{
		{from: i.requirement, fromRef: i.requirementRef, to: i.criterion},
		{from: i.check, fromRef: i.checkRef, to: i.requirement},
	}
}

// blockTypeSupertagSeed seeds the issue of a database: a spec holding a criterion and a
// requirement that serves it, and a Verification document holding a check that serves the
// requirement, each written through the upload route.
func blockTypeSupertagSeed(t *testing.T, handler http.Handler, database *store.Store, deps Deps, project string) blockTypeSupertagIssue {
	t.Helper()
	issue := createInteractionIssue(t, handler, project, "Typed blocks", "A spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "spec", "A spec.\n\n:::criterion{#cr1}\nThe criterion.\n:::\n\n"+
		":::requirement{#r1 serves=\"dispatch://"+issue.Key+"/spec#b-cr1\"}\nThe requirement.\n:::\n")
	verification := uploadDocument(t, handler, owner, "verification.md",
		":::check{#c1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\nThe check.\n:::\n").Artifact
	reconcileUntilNothingOwed(t, handler, deps, issue.Key)
	specKey := blockKeyOf(t, database, issue.PrimaryArtifactID)
	verificationKey := blockKeyOf(t, database, verification.ID)
	return blockTypeSupertagIssue{
		key:            issue.Key,
		criterion:      specKey + "#cr1",
		requirement:    specKey + "#r1",
		check:          verificationKey + "#c1",
		requirementRef: "dispatch://" + issue.Key + "/spec#b-r1",
		checkRef:       "dispatch://" + issue.Key + "/artifact/verification-md#b-c1",
	}
}

// blockTypeSupertagListed reads whether the pointer is listed through each of the three reads of
// the tuple arm: graph_edges, refs.BacklinkCounts and GET /api/v1/references?from=<the citing
// block's ref>.
func blockTypeSupertagListed(t *testing.T, handler http.Handler, database *store.Store, pointer blockTypeSupertagPointer) map[string]bool {
	t.Helper()
	ctx := context.Background()
	var edges int
	if err := database.Pool.QueryRow(ctx,
		`select count(*)::int from graph_edges where from_id = $1 and kind = 'serves' and to_id = $2`, pointer.from, pointer.to).Scan(&edges); err != nil {
		t.Fatalf("read graph_edges for the pointer from %s to %s: %v", pointer.from, pointer.to, err)
	}
	counts, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, refs.BlockNodeKind, []string{pointer.to}, nil)
	if err != nil {
		t.Fatalf("count the backlinks of %s: %v", pointer.to, err)
	}
	referenced := false
	for _, edge := range graphEdges(t, handler, url.Values{"from": {pointer.fromRef}}).Edges {
		referenced = referenced || edge.Kind == "serves"
	}
	return map[string]bool{"graph_edges": edges > 0, "refs.BacklinkCounts": counts[pointer.to] > 0, "GET /api/v1/references": referenced}
}

// blockTypeSupertagRequireListed fails t for each read of each pointer that does not answer want
// (listed where want is true, hidden where it is false), with message as its format over the
// pointer's source, its target, the read and the answer.
func blockTypeSupertagRequireListed(t *testing.T, handler http.Handler, database *store.Store, issue blockTypeSupertagIssue, want bool, message string) {
	t.Helper()
	answer := func(listed bool) string {
		if listed {
			return "listed"
		}
		return "hidden"
	}
	for _, pointer := range issue.pointers() {
		reads := blockTypeSupertagListed(t, handler, database, pointer)
		for _, read := range []string{"graph_edges", "refs.BacklinkCounts", "GET /api/v1/references"} {
			if reads[read] != want {
				t.Errorf(message, pointer.from, pointer.to, read, answer(reads[read]), answer(want))
			}
		}
	}
}

// blockTypeSupertagFunction is the text of the function name, as pg_proc holds it.
func blockTypeSupertagFunction(t *testing.T, database *store.Store, name string) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(string_agg(prosrc, E'\n'), '') from pg_proc where proname = $1`, name).Scan(&text); err != nil {
		t.Fatalf("read %s from pg_proc: %v", name, err)
	}
	if text == "" {
		t.Fatalf("pg_proc holds no function %s", name)
	}
	return text
}

// blockTypeSupertagReadsRow is whether the text of function name names document_blocks.
func blockTypeSupertagReadsRow(t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	return strings.Contains(blockTypeSupertagFunction(t, database, name), "document_blocks")
}

// blockTypeSupertagBoot boots this head's envoy-dispatch, stamped with blockTypeSupertagCommit,
// over the database databaseURL names, on a loopback port the test holds until the process serves
// on it, and answers once it logs that it serves. It inherits nothing from the test's environment.
// The server reads its two test settings, which turn the embedder off and put the maintenance
// sweep a day apart, only beside DISPATCH_TEST_HOOKS=1, and refuses to boot on either without it;
// it sets no hold, so nothing holds the boot backfill or the step that follows it.
func blockTypeSupertagBoot(t *testing.T, databaseURL string) *cmdtest.Process {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-dispatch", Dir: "../../../cmd/dispatch",
		Flags: []string{"-ldflags", "-X main.buildCommit=" + blockTypeSupertagCommit},
	})
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	environment := map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home,
		"DATABASE_URL":                             databaseURL,
		"DISPATCH_AGENT_TOKEN":                     "block-type-supertag-token",
		"DISPATCH_IDENTITY":                        "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":         "1",
		"DISPATCH_LISTEN_HOST":                     "127.0.0.1",
		"DISPATCH_PORT":                            strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST":                        home,
		"DISPATCH_NATS_DISABLED":                   "1",
		"DISPATCH_SIGNING_KEY":                     "block-type-supertag-signing-key",
		"DISPATCH_TEST_HOOKS":                      "1",
		"DISPATCH_TEST_EMBEDDER_OFF":               "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "24h",
	}
	cmd := exec.Command(binary)
	cmd.Dir = home
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	slices.Sort(cmd.Env)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "envoy-dispatch", cmd)
	process.WaitForOutput(t, `msg="dispatch: listening" addr=127.0.0.1:`+strconv.Itoa(held.Port))
	return process
}

// blockTypeSupertagStop stops the process with SIGTERM, as a deploy does, and answers what it
// wrote.
func blockTypeSupertagStop(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	return process.Output.String()
}

// blockTypeSupertagStepEnded are the lines the boot's typed block supertags step ends with
// (graphcensus.RunTypedBlockSupertagsStep): it restated both functions, it leaves them reading the
// rows and says why, or it failed, which cmd/dispatch's startBootBackfill logs. A step that finds
// neither function reading the rows ends with no line, which a boot over a database the step has
// not restated never meets.
var blockTypeSupertagStepEnded = []string{
	`msg="dispatch: the typed block supertags step restated `,
	`msg="dispatch: the typed block supertags step leaves `,
	`msg="dispatch: the typed block supertags step failed"`,
}

// blockTypeSupertagBackfillEnded are the lines with which the boot's run of the backfill ends
// with no done line, skipped at its bound or failed (cmd/dispatch's runBootBackfill): a run that
// logs no done line never reaches the step.
var blockTypeSupertagBackfillEnded = []string{`msg="dispatch: boot backfill skipped`, `msg="dispatch: boot backfill failed`}

// blockTypeSupertagWaitStep waits until the process, booted over a database whose two functions
// still read the rows, logs how its boot's typed block supertags step ended, and fails t where the
// boot's run of the backfill ended with no done line, so the step never ran, or where the process
// exited first. The step logs each block it names while its transaction holds a connection of the
// pool, and a stopping process exits only once its connections are back, so the log the stop then
// answers holds every line the step wrote.
func blockTypeSupertagWaitStep(t *testing.T, process *cmdtest.Process) {
	t.Helper()
	logged := func(output string, lines []string) bool {
		return slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(output, line) })
	}
	exited := false
	output := testwait.Until(t, "the boot's typed block supertags step to log how it ended", func() (string, bool) {
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		output := process.Output.String()
		return output, exited || logged(output, blockTypeSupertagStepEnded) || logged(output, blockTypeSupertagBackfillEnded)
	})
	switch {
	case logged(output, blockTypeSupertagStepEnded):
	case exited:
		t.Fatalf("envoy-dispatch exited before its typed block supertags step ended:\n%s", output)
	default:
		t.Fatalf("the boot's run of the backfill ended with no done line, so the typed block supertags step never ran:\n%s", output)
	}
}

// blockTypeSupertagAnnounce writes the announcement of another build than the one the test boots,
// listing tupleKinds, which is what the step reads of the fleet before it (R26 of the issue-tree
// spec).
func blockTypeSupertagAnnounce(t *testing.T, database *store.Store, tupleKinds []string) {
	t.Helper()
	rollbackAnnounce(t, database, blockTypeSupertagEarlier, tupleKinds)
}

// blockTypeSupertagSetRow sets the type of the document_blocks row of the node address to typ,
// leaving its node as it was.
func blockTypeSupertagSetRow(t *testing.T, database *store.Store, address, typ string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update document_blocks set type = $2 where node_id = $1`, address, typ); err != nil {
		t.Fatalf("set the type of the row of %s to %s: %v", address, typ, err)
	}
}

// blockTypeSupertagSetNode sets the supertag of the node of address to supertag in the store
// alone, leaving the row of the block as it was.
func blockTypeSupertagSetNode(t *testing.T, database *store.Store, address, supertag string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update graph_nodes set supertag = $2 where kind = $3 and id = $1`, address, supertag, refs.BlockNodeKind); err != nil {
		t.Fatalf("set the supertag of the node of %s to %s: %v", address, supertag, err)
	}
}

// blockTypeSupertagPlan is the plan of the text of function name, prepared with its argument types
// and run with arguments, as the planner plans it generically with sequential scans off, one line
// a plan node. A prepared statement belongs to the session of the connection that prepared it, and
// the transaction's rollback leaves it there, so the plan holds one connection of the pool from its
// transaction to the deallocate of the statement on that connection, once the rollback has ended
// the transaction and its settings: the connection goes back to the pool holding no statement the
// next plan prepares under the same name.
func blockTypeSupertagPlan(t *testing.T, database *store.Store, name, types, arguments string) string {
	t.Helper()
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the plan of %s: %v", name, err)
	}
	defer connection.Release()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan of %s: %v", name, err)
	}
	prepared := false
	defer func() {
		_ = tx.Rollback(ctx)
		if !prepared {
			return
		}
		if _, err := connection.Exec(ctx, `deallocate blocktype_supertag_plan`); err != nil {
			t.Errorf("deallocate the plan of %s: %v", name, err)
		}
	}()
	for _, statement := range []string{
		`set local enable_seqscan = off`,
		`set local plan_cache_mode = force_generic_plan`,
		`prepare blocktype_supertag_plan (` + types + `) as ` + blockTypeSupertagFunction(t, database, name),
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("plan %s: %s: %v", name, statement, err)
		}
	}
	prepared = true
	rows, err := tx.Query(ctx, `explain (costs off) execute blocktype_supertag_plan (`+arguments+`)`)
	if err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan the plan of %s: %v", name, err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the plan of %s: %v", name, err)
	}
	return strings.Join(lines, "\n")
}

// blockTypeSupertagRequireRestated reads the text of block_pointer_targets and of
// block_node_listed from pg_proc once a boot step has ended, logs what the search for
// document_blocks finds in each, and fails t, printing the function's text and the server log,
// for each that names the table. The same search over the text of block_ref_listed, which keeps
// the row, must find it, and its reading goes into the log too, so the empty answer is the code's
// and not the search's.
func blockTypeSupertagRequireRestated(t *testing.T, database *store.Store, boot string) {
	t.Helper()
	for _, name := range []string{"block_pointer_targets", "block_node_listed"} {
		text := blockTypeSupertagFunction(t, database, name)
		found := strings.Count(text, "document_blocks")
		t.Logf("the search for document_blocks in the text of %s that pg_proc holds after the boot step finds it %d time(s) in:\n%s", name, found, text)
		if found > 0 {
			t.Errorf("%s reads document_blocks after the boot step:\n%s\nserver log:\n%s", name, text, boot)
		}
	}
	kept := blockTypeSupertagFunction(t, database, "block_ref_listed")
	found := strings.Count(kept, "document_blocks")
	t.Logf("the same search over the text of block_ref_listed, which keeps the row, finds document_blocks %d time(s) in:\n%s", found, kept)
	if found == 0 {
		t.Errorf("block_ref_listed does not name document_blocks, which it keeps the row for:\n%s", kept)
	}
}

// blockTypeSupertagCensusOf is the kind block_type of the store census of database.
func blockTypeSupertagCensusOf(t *testing.T, database *store.Store) graphcensus.KindReport {
	t.Helper()
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString(), false, docs.ReturnDeclined)
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind == "block_type" {
			return kind
		}
	}
	t.Fatalf("the store census reports no kind block_type")
	return graphcensus.KindReport{}
}

// blockTypeSupertagOwed is how many documents owe their block index, as the step's proof counts
// them (graphcensus.RunTypedBlockSupertagsStep): a version not indexed yet, or one marked owed.
func blockTypeSupertagOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from document_block_versions b where b.version is null or b.store_owed_at is not null`).Scan(&owed); err != nil {
		t.Fatalf("count the documents that owe their block index: %v", err)
	}
	return owed
}

// blockTypeSupertagStepLock is graphcensus' viewEndStepLock, the transaction advisory lock the
// boot's two steps over graph_edges' reads take one after the other on the backfill's goroutine
// (graphcensus.RunViewArmsStep, then graphcensus.RunTypedBlockSupertagsStep), each before it tests
// its condition.
const blockTypeSupertagStepLock int64 = 0x4456494557454E44

// blockTypeSupertagLockWaiters is how many requests of the step lock in database wait ungranted.
// pg_locks shows a bigint advisory key with its high half in classid, its low half in objid and
// objsubid 1, in the database it was taken in.
func blockTypeSupertagLockWaiters(t *testing.T, database *store.Store) int {
	t.Helper()
	var waiting int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int from pg_locks
		where locktype = 'advisory' and not granted and objsubid = 1
		  and database = (select oid from pg_database where datname = current_database())
		  and ((classid::bigint << 32) | objid::bigint) = $1
	`, blockTypeSupertagStepLock).Scan(&waiting); err != nil {
		t.Fatalf("read the requests that wait on the step lock: %v", err)
	}
	return waiting
}

// blockTypeSupertagLockHold is a request of the test's for the step lock at the session level, on
// a connection of its own, made on a goroutine of its own since it waits while another holds the
// lock.
type blockTypeSupertagLockHold struct {
	conn     *pgxpool.Conn
	acquired chan error
	released bool
}

// blockTypeSupertagHoldLock asks for the step lock and answers at once; acquired answers once the
// lock is held, or the error the request ended with. Its cleanup ends a request still waiting,
// releases the lock and gives the connection back, where unlock has not.
func blockTypeSupertagHoldLock(t *testing.T, database *store.Store, what string) *blockTypeSupertagLockHold {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		cancel()
		t.Fatalf("take a connection to hold the step lock %s: %v", what, err)
	}
	hold := &blockTypeSupertagLockHold{conn: conn, acquired: make(chan error, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, blockTypeSupertagStepLock)
		hold.acquired <- err
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if !hold.released {
			_, _ = conn.Exec(context.Background(), `select pg_advisory_unlock_all()`)
			conn.Release()
		}
	})
	return hold
}

// wait waits until the request holds the step lock, and fails t where it ended with an error.
func (h *blockTypeSupertagLockHold) wait(t *testing.T, what string) {
	t.Helper()
	if err := testwait.Receive(t, what, h.acquired); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// unlock releases the step lock the request holds and gives its connection back.
func (h *blockTypeSupertagLockHold) unlock(t *testing.T) {
	t.Helper()
	var unlocked bool
	err := h.conn.QueryRow(context.Background(), `select pg_advisory_unlock($1)`, blockTypeSupertagStepLock).Scan(&unlocked)
	h.conn.Release()
	h.released = true
	if err != nil || !unlocked {
		t.Fatalf("release the step lock the test holds: %v (released: %v)", err, unlocked)
	}
}

// blockTypeSupertagBootPastTheStep boots envoy-dispatch over database, stops it once its typed
// block supertags step has ended, and answers what the process wrote. That step logs nothing where
// it finds both functions done, so the test holds the step lock before the boot: the boot's step
// over graph_edges' four arms, which takes the lock first, waits on it; a second request of the
// test's queues behind that step, so it holds the lock once that step ends, and the typed block
// supertags step, which asks for the lock next, waits behind it; a third request queues behind
// that step, and holds the lock only once that step's transaction has ended.
func blockTypeSupertagBootPastTheStep(t *testing.T, database *store.Store) string {
	t.Helper()
	waiting := func(what string, requests int) {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return blockTypeSupertagLockWaiters(t, database) >= requests })
	}
	first := blockTypeSupertagHoldLock(t, database, "before the boot")
	first.wait(t, "the test to hold the step lock before the boot")
	process := blockTypeSupertagBoot(t, database.Pool.Config().ConnString())
	waiting("the boot's step over graph_edges' four arms to wait on the step lock", 1)
	second := blockTypeSupertagHoldLock(t, database, "behind the step over the four arms")
	waiting("a second request of the test's to wait on the step lock behind that step", 2)
	first.unlock(t)
	second.wait(t, "the step over the four arms to end, so that the test's second request holds the step lock")
	waiting("the typed block supertags step to wait on the step lock", 1)
	third := blockTypeSupertagHoldLock(t, database, "behind the typed block supertags step")
	waiting("a third request of the test's to wait on the step lock behind that step", 2)
	second.unlock(t)
	third.wait(t, "the typed block supertags step to end, so that the test's third request holds the step lock")
	third.unlock(t)
	return blockTypeSupertagStop(t, process)
}

// The tuple arm of graph_edges reads a block's type from the block's node, where it read it from
// document_blocks.type (R26 of the issue-tree spec): block_pointer_targets reads the type of a
// pointer's source and block_node_listed the type of its target, and a step of every boot moves
// both onto the node's supertag in four databases, each as a deployment meets it.
func TestTheTupleArmReadsABlocksTypeFromItsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// A check's serves allows a requirement alone (pmdoc/schema/blocks.json), which every pointer
	// below rests on: a requirement whose row or node says check serves a criterion its type does
	// not allow, and the check's serves names a block of that type.
	checkAttributes, declared := pmdoc.BlockTypeAttributes("check")
	checkServes := checkAttributes.Get("serves").Targets
	t.Logf("the installed schema's check allows its serves to name %v", checkServes)
	if !declared || !slices.Equal(checkServes, []string{"requirement"}) {
		t.Fatalf("a check's serves allows %v (declared: %v), want a requirement alone, which the pointers of the four databases rest on", checkServes, declared)
	}

	// The first database is migrated and seeded, and its newest announcement that names another
	// commit lists no typed_block_supertags: a fleet whose build before moves nothing. The step
	// leaves both functions as the release before has them, so both pointers are listed while the
	// requirement's row says requirement, and a row that says check leaves both hidden.
	t.Run("a fleet that does not list the capability", func(t *testing.T) {
		database := storetest.Open(t)
		handler, _, deps := newTestServer(t, testServerOptions{store: database})
		issue := blockTypeSupertagSeed(t, handler, database, deps, "TYPEA")
		before := map[string]string{
			"block_pointer_targets": blockTypeSupertagFunction(t, database, "block_pointer_targets"),
			"block_node_listed":     blockTypeSupertagFunction(t, database, "block_node_listed"),
		}
		blockTypeSupertagAnnounce(t, database, []string{"part_of"})
		process := blockTypeSupertagBoot(t, database.Pool.Config().ConnString())
		blockTypeSupertagWaitStep(t, process)
		boot := blockTypeSupertagStop(t, process)
		for name, text := range before {
			if after := blockTypeSupertagFunction(t, database, name); after != text {
				t.Errorf("the boot step restated %s over a fleet that lists no %s:\n%s\nserver log:\n%s", name, blockTypeSupertagCapability, after, boot)
			}
		}
		for name := range before {
			if !blockTypeSupertagReadsRow(t, database, name) {
				t.Errorf("%s reads no document_blocks after a boot over a fleet that lists no %s, where the release before reads the row:\n%s",
					name, blockTypeSupertagCapability, blockTypeSupertagFunction(t, database, name))
			}
		}
		// With the row as the seed wrote it both functions list both pointers, so the update of the
		// one row is what hides them below.
		blockTypeSupertagRequireListed(t, handler, database, issue, true,
			"the pointer from %s to %s: %s answers it %s, want %[5]s: the functions read the row, which says requirement as the seed wrote it")
		blockTypeSupertagSetRow(t, database, issue.requirement, "check")
		blockTypeSupertagRequireListed(t, handler, database, issue, false,
			"the pointer from %s to %s: %s answers it %s, want %[5]s: the functions read the row, which says check")
	})

	// The second database is one the test makes with storetest.Empty and boots, so the migrations
	// and the step run over a database the boot created from empty. The step restates both
	// functions, which then read no document_blocks, while block_ref_listed keeps the row.
	t.Run("a database the boot created from empty", func(t *testing.T) {
		url := storetest.Empty(t)
		process := blockTypeSupertagBoot(t, url)
		database, err := store.Open(ctx, url)
		if err != nil {
			t.Fatalf("open the database the boot created: %v", err)
		}
		t.Cleanup(database.Pool.Close)
		// The step logs how it ended once it has restated both functions, so the test reads their
		// text after that line and never waits on the text it then searches.
		blockTypeSupertagWaitStep(t, process)
		boot := blockTypeSupertagStop(t, process)
		blockTypeSupertagRequireRestated(t, database, boot)
		// No build but the one booted here has announced itself over the database it created, so the
		// restatement above rests on the boot's read of the database as one it creates from empty
		// alone: the newest announcement of another build that lists the capability would restate
		// both functions whatever the boot read.
		var others []string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(commit order by seq), '{}') from server_build_announcements where commit <> $1
		`, blockTypeSupertagCommit).Scan(&others); err != nil {
			t.Fatalf("read the announcements over the database the boot created: %v", err)
		}
		if len(others) > 0 {
			t.Errorf("builds other than the one booted announced themselves over the database it created from empty, %v, so its restatement of both functions does not rest on its read of the database as empty:\nserver log:\n%s", others, boot)
		}

		handler, _, deps := newTestServer(t, testServerOptions{store: database})
		issue := blockTypeSupertagSeed(t, handler, database, deps, "TYPEB")
		message := "the pointer from %s to %s follows the row's type, not the node's supertag: %s answers it %s"
		// The row says check and the node says requirement: both functions read the node, so both
		// pointers are listed.
		blockTypeSupertagSetRow(t, database, issue.requirement, "check")
		blockTypeSupertagRequireListed(t, handler, database, issue, true, message+" (want %[5]s)")
		// The row says requirement again and the node, in the store alone, says check: both pointers
		// are hidden.
		blockTypeSupertagSetRow(t, database, issue.requirement, "requirement")
		blockTypeSupertagSetNode(t, database, issue.requirement, "check")
		blockTypeSupertagRequireListed(t, handler, database, issue, false, message+" (want %[5]s)")

		// No read gets slower: over 50,000 seeded blocks, after analyze, each restated function
		// reads graph_nodes through its primary key and holds no Seq Scan.
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'block', 'SEEDED/doc#b' || g, 'block', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 50000) g
		`); err != nil {
			t.Fatalf("seed 50,000 blocks: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `analyze graph_nodes`); err != nil {
			t.Fatalf("analyze graph_nodes: %v", err)
		}
		for _, function := range []struct{ name, types, arguments string }{
			{"block_pointer_targets", "text, text", `'SEEDED/doc#b25000', 'serves'`},
			{"block_node_listed", "text[], text", `array['requirement'], 'SEEDED/doc#b25000'`},
		} {
			plan := blockTypeSupertagPlan(t, database, function.name, function.types, function.arguments)
			t.Logf("the plan of %s:\n%s", function.name, plan)
			if strings.Contains(plan, "Seq Scan") {
				t.Errorf("%s reads a block's type by a Seq Scan:\n%s", function.name, plan)
			}
			if !strings.Contains(plan, "graph_nodes_pkey") {
				t.Errorf("%s reads a block's type by no scan of graph_nodes_pkey:\n%s", function.name, plan)
			}
			// The type is read from the node alone: a plan node that reads the projection reads it
			// from the row, beside whatever probe of graph_nodes_pkey the plan also holds.
			for _, line := range strings.Split(plan, "\n") {
				if strings.Contains(line, "document_blocks") {
					t.Errorf("%s reads a block's type by %s:\n%s", function.name, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "->")), plan)
				}
			}
		}
	})

	// The third database is migrated and seeded, its census reads zero, nothing is owed, and its
	// newest announcement that names another commit lists typed_block_supertags: the case a
	// deployment meets. The step restates both functions, and a second boot finds both done and
	// runs no census.
	t.Run("a fleet that lists the capability", func(t *testing.T) {
		database := storetest.Open(t)
		handler, _, deps := newTestServer(t, testServerOptions{store: database})
		issue := blockTypeSupertagSeed(t, handler, database, deps, "TYPEC")
		census, owed := blockTypeSupertagCensusOf(t, database), blockTypeSupertagOwed(t, database)
		t.Logf("before the boot the census of kind block_type reads %d rows, %d nodes, %d row and %d node difference(s), and %d documents owe their block index",
			census.Rows, census.Nodes, census.RowDifferences, census.NodeDifferences, owed)
		if census.Rows == 0 || census.Nodes == 0 || census.RowDifferences != 0 || census.NodeDifferences != 0 || owed != 0 {
			t.Fatalf("the third database is not the one a deployment meets: its census of kind block_type reads %d rows, %d nodes, %d row and %d node difference(s), and %d documents owe their block index, want rows and nodes, no difference and nothing owed",
				census.Rows, census.Nodes, census.RowDifferences, census.NodeDifferences, owed)
		}
		blockTypeSupertagAnnounce(t, database, []string{blockTypeSupertagCapability})
		process := blockTypeSupertagBoot(t, database.Pool.Config().ConnString())
		blockTypeSupertagWaitStep(t, process)
		first := blockTypeSupertagStop(t, process)
		t.Logf("the first boot's log:\n%s", first)
		if !strings.Contains(first, blockTypeSupertagStepEnded[0]) {
			t.Errorf("the first boot's typed block supertags step restated nothing over a fleet that lists %s:\n%s", blockTypeSupertagCapability, first)
		}
		blockTypeSupertagRequireRestated(t, database, first)
		restated := map[string]string{
			"block_pointer_targets": blockTypeSupertagFunction(t, database, "block_pointer_targets"),
			"block_node_listed":     blockTypeSupertagFunction(t, database, "block_node_listed"),
		}
		// A census of kind block_type would name this check, whose node now carries block, as the
		// fourth database's step names its check: a second boot that ran one logs it.
		blockTypeSupertagSetNode(t, database, issue.check, refs.BlockSupertag)
		second := blockTypeSupertagBootPastTheStep(t, database)
		t.Logf("the second boot's log:\n%s", second)
		for name, text := range restated {
			if blockTypeSupertagReadsRow(t, database, name) {
				t.Errorf("%s reads document_blocks after a second boot", name)
			}
			if after := blockTypeSupertagFunction(t, database, name); after != text {
				t.Errorf("the second boot, which finds both functions done, restated %s again:\n%s", name, after)
			}
		}
		for _, line := range append(slices.Clone(blockTypeSupertagStepEnded), `msg="dispatch: the typed block supertags step found a block`) {
			if strings.Contains(second, line) {
				t.Errorf("the second boot, which finds both functions done, logs %s, which its step writes only past that finding:\n%s", line, second)
			}
		}
		if strings.Contains(second, issue.check) {
			t.Errorf("the second boot, which finds both functions done, ran a census: its log names the block %s, whose node carries block:\n%s", issue.check, second)
		}
		if strings.Contains(second, "block_type") {
			t.Errorf("the second boot, which finds both functions done, names the census of kind block_type in its log:\n%s", second)
		}
		blockTypeSupertagSetNode(t, database, issue.check, "check")
	})

	// The fourth database is like the third, but one check's node carries block. Once the step has
	// ended, it has left both functions as they are, each text as the boot found it, and the server
	// log names that block.
	t.Run("a database where one check's node carries block", func(t *testing.T) {
		database := storetest.Open(t)
		handler, _, deps := newTestServer(t, testServerOptions{store: database})
		issue := blockTypeSupertagSeed(t, handler, database, deps, "TYPED")
		blockTypeSupertagSetNode(t, database, issue.check, "block")
		blockTypeSupertagAnnounce(t, database, []string{blockTypeSupertagCapability})
		names := []string{"block_pointer_targets", "block_node_listed"}
		before := make([]string, len(names))
		for index, name := range names {
			before[index] = blockTypeSupertagFunction(t, database, name)
		}
		process := blockTypeSupertagBoot(t, database.Pool.Config().ConnString())
		blockTypeSupertagWaitStep(t, process)
		boot := blockTypeSupertagStop(t, process)
		for index, name := range names {
			if !blockTypeSupertagReadsRow(t, database, name) {
				t.Errorf("the boot step restated %s over a database where the node of %s carries block", name, issue.check)
			}
			if after := blockTypeSupertagFunction(t, database, name); after != before[index] {
				t.Errorf("the boot step rewrote %s over a database where the node of %s carries block, want its text as the boot found it:\n%s\nwas:\n%s\nserver log:\n%s",
					name, issue.check, after, before[index], boot)
			}
		}
		if !strings.Contains(boot, issue.check) {
			t.Errorf("the server log does not name the block %s whose node carries block:\n%s", issue.check, boot)
		}
	})

	// No read selects block nodes by the supertag block.
	t.Run("no read selects block nodes by the supertag block", blockTypeSupertagRequireNoBlockRead)
}

// blockTypeSupertagReadPatterns are the forms of a read that compares a supertag with block: SQL
// text or Go over the literal or over refs.BlockSupertag.
var blockTypeSupertagReadPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)supertag\s*(?:=|<>|!=)\s*\(?\s*'block'`),
	regexp.MustCompile(`(?i)supertag\s+(?:not\s+)?in\s*\(\s*'block'`),
	regexp.MustCompile("(?i)supertag\\s*(?:=|<>|!=)\\s*'[`\"]\\s*\\+\\s*(?:refs\\.)?BlockSupertag"),
	regexp.MustCompile(`[Ss]upertag\s*(?:==|!=)\s*(?:(?:refs\.)?BlockSupertag\b|"block")`),
}

// blockTypeSupertagBindCompare is SQL text that compares a supertag with a bind parameter,
// `supertag = $n` or `supertag = any($n…)`, the parameter's number its second group. Its first
// group is the `set` or the comma before it where the text assigns a supertag, which no read does.
var blockTypeSupertagBindCompare = regexp.MustCompile(`(?i)(\bset\s+|,\s*)?\b(?:\w+\.)?supertag\s*(?:=|<>|!=)\s*(?:any\s*\(\s*)?\$(\d+)\b`)

// blockTypeSupertagSource is one Go file the scan reads: its name, its bytes, and its parse, nil
// where the bytes do not parse, with the error.
type blockTypeSupertagSource struct {
	name   string
	source []byte
	fset   *token.FileSet
	file   *ast.File
	err    error
}

// blockTypeSupertagParse parses source, the Go file name.
func blockTypeSupertagParse(name string, source []byte) blockTypeSupertagSource {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
	return blockTypeSupertagSource{name: name, source: source, fset: fset, file: file, err: err}
}

// blockTypeSupertagSQLText is the SQL text expression builds out of string literals: a literal, a
// sum of literals and other terms, or the name of a package-level constant or variable that
// statements holds, each other term standing as one placeholder.
func blockTypeSupertagSQLText(expression ast.Expr, statements map[string]string) string {
	var text strings.Builder
	var walk func(ast.Expr)
	walk = func(expression ast.Expr) {
		switch expression := expression.(type) {
		case *ast.BasicLit:
			if value, err := strconv.Unquote(expression.Value); expression.Kind == token.STRING && err == nil {
				text.WriteString(value)
				return
			}
		case *ast.BinaryExpr:
			if expression.Op == token.ADD {
				walk(expression.X)
				walk(expression.Y)
				return
			}
		case *ast.ParenExpr:
			walk(expression.X)
			return
		case *ast.Ident:
			if value, held := statements[expression.Name]; held {
				text.WriteString(value)
				return
			}
		}
		text.WriteString(" ? ")
	}
	walk(expression)
	return text.String()
}

// blockTypeSupertagStatements is the SQL text (blockTypeSupertagSQLText) of each package-level
// constant and variable of files, the files of one package, by name: a statement a call passes by
// its name.
func blockTypeSupertagStatements(files []blockTypeSupertagSource) map[string]string {
	statements := map[string]string{}
	for _, file := range files {
		if file.file == nil {
			continue
		}
		for _, declaration := range file.file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST && general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for index, name := range value.Names {
					if index < len(value.Values) {
						statements[name.Name] = blockTypeSupertagSQLText(value.Values[index], nil)
					}
				}
			}
		}
	}
	return statements
}

// blockTypeSupertagNamesBlock is whether expression names the supertag block anywhere inside it:
// refs.BlockSupertag, or the literal "block", as in a slice a parameter of `any` takes.
func blockTypeSupertagNamesBlock(expression ast.Expr) bool {
	named := false
	ast.Inspect(expression, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			named = named || node.Name == "BlockSupertag"
		case *ast.BasicLit:
			named = named || blockTypeSupertagIsLiteral(node)
		}
		return !named
	})
	return named
}

// blockTypeSupertagIsBlock is whether expression is refs.BlockSupertag itself.
func blockTypeSupertagIsBlock(expression ast.Expr) bool {
	switch expression := expression.(type) {
	case *ast.Ident:
		return expression.Name == "BlockSupertag"
	case *ast.SelectorExpr:
		return expression.Sel.Name == "BlockSupertag"
	}
	return false
}

// blockTypeSupertagIsLiteral is whether expression is the literal "block".
func blockTypeSupertagIsLiteral(expression ast.Expr) bool {
	literal, ok := expression.(*ast.BasicLit)
	return ok && literal.Kind == token.STRING && literal.Value == `"block"`
}

// blockTypeSupertagNamesSupertag is whether expression is a supertag by its name: a name, a field,
// an element or a call whose name holds "supertag".
func blockTypeSupertagNamesSupertag(expression ast.Expr) bool {
	switch expression := expression.(type) {
	case *ast.Ident:
		return strings.Contains(strings.ToLower(expression.Name), "supertag")
	case *ast.SelectorExpr:
		return strings.Contains(strings.ToLower(expression.Sel.Name), "supertag")
	case *ast.IndexExpr:
		return blockTypeSupertagNamesSupertag(expression.X)
	case *ast.CallExpr:
		return blockTypeSupertagNamesSupertag(expression.Fun)
	case *ast.ParenExpr:
		return blockTypeSupertagNamesSupertag(expression.X)
	}
	return false
}

// blockTypeSupertagScan is the symbols of file, a Go file of a package whose package-level
// statements statements holds (blockTypeSupertagStatements), that hold a read comparing a supertag
// with block, as `<name>: <symbol> selects block nodes by the supertag block`: a form of
// blockTypeSupertagReadPatterns in its text; a call whose SQL text compares a supertag with a bind
// parameter (blockTypeSupertagBindCompare) that the call passes refs.BlockSupertag or "block" in;
// a Go comparison of refs.BlockSupertag with anything, on either side, or of "block" with a
// supertag; and a case of refs.BlockSupertag, or a case of "block" in a switch over a supertag.
// The symbol is the function holding the read, or the package level where none does.
func blockTypeSupertagScan(t *testing.T, file blockTypeSupertagSource, statements map[string]string) []string {
	t.Helper()
	var offsets []int
	for _, pattern := range blockTypeSupertagReadPatterns {
		for _, found := range pattern.FindAllIndex(file.source, -1) {
			offsets = append(offsets, found[0])
		}
	}
	if file.err != nil {
		if len(offsets) > 0 {
			t.Fatalf("parse %s: %v", file.name, file.err)
		}
		return nil
	}
	at := func(node ast.Node) { offsets = append(offsets, file.fset.Position(node.Pos()).Offset) }
	ast.Inspect(file.file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			for index, argument := range node.Args {
				for _, compare := range blockTypeSupertagBindCompare.FindAllStringSubmatch(blockTypeSupertagSQLText(argument, statements), -1) {
					number, err := strconv.Atoi(compare[2])
					if compare[1] == "" && err == nil && index+number < len(node.Args) && blockTypeSupertagNamesBlock(node.Args[index+number]) {
						at(node)
					}
				}
			}
		case *ast.BinaryExpr:
			if (node.Op == token.EQL || node.Op == token.NEQ) &&
				(blockTypeSupertagIsBlock(node.X) || blockTypeSupertagIsBlock(node.Y) ||
					blockTypeSupertagIsLiteral(node.X) && blockTypeSupertagNamesSupertag(node.Y) ||
					blockTypeSupertagIsLiteral(node.Y) && blockTypeSupertagNamesSupertag(node.X)) {
				at(node)
			}
		case *ast.SwitchStmt:
			for _, statement := range node.Body.List {
				for _, expression := range statement.(*ast.CaseClause).List {
					if blockTypeSupertagIsBlock(expression) ||
						node.Tag != nil && blockTypeSupertagIsLiteral(expression) && blockTypeSupertagNamesSupertag(node.Tag) {
						at(expression)
					}
				}
			}
		}
		return true
	})
	if len(offsets) == 0 {
		return nil
	}
	var found []string
	for _, offset := range offsets {
		symbol := "(package level)"
		for _, declaration := range file.file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok &&
				file.fset.Position(function.Pos()).Offset <= offset && offset < file.fset.Position(function.End()).Offset {
				symbol = function.Name.Name
			}
		}
		found = append(found, fmt.Sprintf("%s: %s selects block nodes by the supertag block", file.name, symbol))
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// blockTypeSupertagRequireNoBlockRead proves that no read selects block nodes by the supertag
// block (R26 of the issue-tree spec): every read that finds block nodes selects them by their kind,
// refs.BlockNodeKind. It scans the Go source of internal/dispatch for a read that compares a
// supertag with block, through refs.BlockSupertag or the literal, and finds none; the same scan
// over a copy of one file with such a read planted finds it, and a copy with a read of each form
// that names block in no SQL text - the supertag passed as a bind parameter, compared on the right,
// and a case - finds each, and every reading goes into the log.
func blockTypeSupertagRequireNoBlockRead(t *testing.T) {
	packages := map[string][]blockTypeSupertagSource{}
	var directories []string
	if err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		directory := filepath.Dir(path)
		if _, held := packages[directory]; !held {
			directories = append(directories, directory)
		}
		packages[directory] = append(packages[directory], blockTypeSupertagParse(strings.TrimPrefix(filepath.ToSlash(path), "../"), source))
		return nil
	}); err != nil {
		t.Fatalf("walk internal/dispatch: %v", err)
	}
	var found []string
	scanned := 0
	for _, directory := range directories {
		files := packages[directory]
		statements := blockTypeSupertagStatements(files)
		for _, file := range files {
			scanned++
			found = append(found, blockTypeSupertagScan(t, file, statements)...)
		}
	}
	t.Logf("the scan read %d non-test files of internal/dispatch and found %d reads that select block nodes by the supertag block", scanned, len(found))
	for _, finding := range found {
		t.Error(finding)
	}

	source, err := os.ReadFile("../refs/block_nodes.go")
	if err != nil {
		t.Fatalf("read a file to plant a read in: %v", err)
	}
	planted := append(slices.Clone(source), []byte("\n// plantedBlockRead selects block nodes by the supertag block.\n"+
		"func plantedBlockRead() string {\n\treturn \"select id from graph_nodes where kind = 'x' and supertag = '\" + BlockSupertag + \"'\"\n}\n")...)
	reading := blockTypeSupertagScan(t, blockTypeSupertagParse("refs/block_nodes.go", planted), nil)
	t.Logf("the scan over a copy of refs/block_nodes.go with a read planted finds: %v", reading)
	if !slices.Contains(reading, "refs/block_nodes.go: plantedBlockRead selects block nodes by the supertag block") {
		t.Errorf("the scan finds no read in a copy of refs/block_nodes.go with one planted: %v", reading)
	}

	forms := append(slices.Clone(source), []byte("\n// plantedBoundRead selects block nodes by the supertag block, passed as a bind parameter.\n"+
		"func plantedBoundRead(ctx context.Context, q Queryer) (pgx.Rows, error) {\n"+
		"\treturn q.Query(ctx, `select id from graph_nodes where kind = $1 and supertag = $2`, BlockNodeKind, BlockSupertag)\n}\n"+
		"\n// plantedReversedRead keeps the nodes whose supertag is block.\n"+
		"func plantedReversedRead(nodes []graphstore.Node) (kept []graphstore.Node) {\n"+
		"\tfor _, node := range nodes {\n\t\tif BlockSupertag == node.Supertag {\n\t\t\tkept = append(kept, node)\n\t\t}\n\t}\n\treturn kept\n}\n"+
		"\n// plantedCaseRead says whether the node's supertag is block.\n"+
		"func plantedCaseRead(node graphstore.Node) bool {\n\tswitch node.Supertag {\n\tcase BlockSupertag:\n\t\treturn true\n\t}\n\treturn false\n}\n")...)
	reading = blockTypeSupertagScan(t, blockTypeSupertagParse("refs/block_nodes.go", forms), nil)
	t.Logf("the scan over a copy of refs/block_nodes.go with a bound, a reversed and a case read planted finds: %v", reading)
	for _, symbol := range []string{"plantedBoundRead", "plantedReversedRead", "plantedCaseRead"} {
		if want := "refs/block_nodes.go: " + symbol + " selects block nodes by the supertag block"; !slices.Contains(reading, want) {
			t.Errorf("the scan finds no read %s in a copy of refs/block_nodes.go with it planted: %v", symbol, reading)
		}
	}
}
