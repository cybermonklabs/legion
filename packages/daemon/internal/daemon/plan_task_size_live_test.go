//go:build e2e

// The live proof's driver of a plan task's size, its estimate as a whole number of minutes, at the
// size pull request's head: Dispatch reads it from block schema version 16 and creates it only from
// 18, the plan document writes it as a base-10 integer (size="90"), and each API read of a typed
// block's attributes gives it as a JSON number. Until 18, a size that a version-16 build of the
// release before stored as its total minutes followed by one `m` (size="90m") reads as that count,
// a write keeps it in that form, and no write sets or changes a size, but for a browser's Yjs
// update, which the room takes unchecked and the settlement writes in that form. Legion takes a
// later version of a plan that changes only a running task's size without restarting that task.
// scripts/e2e/plan-task-size.sh builds this driver with `-tags e2e` and owns the nats-server it
// runs against; it starts no database, and the PostgreSQL is the server LEGION_TEST_PG_DSN names.
//
// Dispatch is three real executables the caller builds, run in turn over one disposable database:
// the version-16 build of the release before (6cece6d2631c, sizeV16Env), which stores plans holding
// a size in its unit form; the ordinary build of this source, at its own manifest version, whose
// migrations run forward over what that build stored; and the candidate writer, the same source
// with only its embedded manifest's version raised to size's creatable_since, before which this
// driver raises the disposable store's block types to that version. Once the ordinary build boots,
// every read and write goes through this source's builds. The daemon's plan read of a version
// (dispatch.HTTPClient.PlanDocument, versionBlockAnswer) reads each stored size too. The daemon is
// the whole daemon, booted at the candidate writer over the owner-steps rig (ownerStepsRig), whose
// claimant holds an implementer working; nothing completes or stops that task. What is stood in for
// lies outside the document and the registration: GitHub, Envoy's listener and the panes, which the
// package's fake runtime launches and the driver plays, and a browser page built at 6cece6d2631c,
// which the driver plays over the document's room (plan_task_size_page_test.go). No model is
// called. Where the caller names the dispatch command of the pi-envoy release Legion's pods run
// (sizeDispatchCLIEnv), the driver also reads the document that holds size 90 with that command's
// `doc-read --blocks`.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sizeSince and sizeCreatableSince are the block schema versions that read and create a plan
// task's size: every build from 16 reads it, and the build of 18, the version that creates check's
// branches, is the first that creates it, so no build creates a size before every build serving
// the store reads one.
const (
	sizeSince          = 16
	sizeCreatableSince = 18
)

// sizeMost is the most minutes a write may set a size to, Dispatch's contracts.MinutesAttributeMax;
// a write sets one at least.
const sizeMost = 10000

// sizeSteps is the steps attribute of every task of every plan this driver writes.
const sizeSteps = "implementer reviewer"

// sizeBody is the text of the one task, a, of the plans sizePlan writes.
const sizeBody = "Make the change."

// sizeV16Env names the Dispatch executable built at 6cece6d2631c, the version-16 build of the
// release before, which creates size and stores it as its total minutes followed by one `m`.
const sizeV16Env = "LEGION_E2E_SIZE_V16_BINARY"

// sizeDispatchCLIEnv names the optional dispatch command of the pi-envoy release Legion's pods run,
// an executable the caller gives, such as a wrapper that runs that release's dist/dispatch.js with
// bun. Unset, the deployed command's read of the document stays a person's record.
const sizeDispatchCLIEnv = "LEGION_E2E_SIZE_DISPATCH_CLI"

var (
	// sizeRule is the words of Dispatch's refusal of a size that is no whole number of minutes
	// from 1 to sizeMost, in a write that sets or changes a size.
	sizeRule = fmt.Sprintf("must be a whole number of minutes from 1 to %d", sizeMost)
	// sizeStaged is the words of the ordinary build's refusal of a write that gives a size to a task
	// that holds none: it reads a size and creates none.
	sizeStaged = `this Dispatch build reads attribute "size" of typed block "plan_task" but cannot write it yet`
)

// sizeHeld is the words of the ordinary build's refusal of a write that changes the size task id
// holds, size, a whole number of minutes in either spelling: the write may give it again, as the
// number or in markdown in either spelling, or remove it.
func sizeHeld(id, size string) string {
	count := sizeCount(size)
	return fmt.Sprintf(`typed block %q of type "plan_task" holds attribute "size" as %s, and this Dispatch build cannot change it yet: give it %s (in markdown, %s or %sm), or remove it`,
		id, count, count, count, count)
}

// sizeUnitSpellings is each spelling of a size with a unit, other than the one a version-16 build
// stored, that no build of this source reads.
var sizeUnitSpellings = []string{"1h30m", "2h", "90s", "90M"}

// sizeChanges is each size the candidate writer gives task a after it creates the plan with 90,
// in order: a change, the removal (""), then a middle value, the least and the most.
var sizeChanges = []string{"45", "", "120", "1", "10000"}

// sizeRefused is each size every write of the candidate writer must refuse: a duration with a
// unit, zero, a sign, more than sizeMost and a fraction.
var sizeRefused = []string{"1h30m", "90m", "0", "-1", "+5", "10001", "1.5", "30s"}

// TestPlanTaskSizeLive proves c-size-document's and c-size-plan's parts that a program drives at
// the size pull request's head. The version-16 build stores plans holding size="90m", "0m" and
// "10001m", and a copy of the one holding 90m. The ordinary build reads size and refuses to create
// one; it reads each stored size as the JSON number it counts in every API read and the daemon's
// plan read; it refuses every other unit spelling; it keeps a stored size through an unrelated edit
// and a write that repeats it in either spelling, in the copy also beside an open comment anchored
// in the task's text, refuses each write that changes a size or gives a task one through each
// write path, and takes its removal; it takes a page's Yjs update giving a task size 45 and writes
// it 45m, every read giving 45. The candidate writer creates, changes and removes a size, every
// API read giving it as a JSON number, and the deployed dispatch command, where the caller names
// one, lists every block of the document that holds size 90; the writer refuses every value
// outside the integer form with no stored change, and the ordinary build then reads every version
// the writer stored, writing each size in the stored form and giving the same number. Over the
// candidate writer, a plan whose second version changes only a running task's size is taken, and
// the task, its step, its phase entry and its worker stay as they were.
func TestPlanTaskSizeLive(t *testing.T) {
	t.Parallel()
	proof := newLiveProof(t, "scripts/e2e/plan-task-size.sh")
	root := liveCheckout(t)
	v16 := requiredSizeInput(t, sizeV16Env)
	reader := requiredSizeInput(t, "LEGION_E2E_SIZE_READER_BINARY")
	writer := requiredSizeInput(t, "LEGION_E2E_SIZE_WRITER_BINARY")
	cli := ""
	if os.Getenv(sizeDispatchCLIEnv) != "" {
		cli = requiredSizeInput(t, sizeDispatchCLIEnv)
	}
	options := scratchDispatchOptions{root: root, binary: v16}
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
	}
	d := startScratchDispatchOn(t, options)
	key := createScratchDispatchIssue(t, d.base)
	doc := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t}, dispatch: d, walkIssue: walkIssue{key: key}}}
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	proof.step("c-size-document", func() {
		stored, anchored := v16StoresSizes(doc, conn, key)
		proof.note("version-16 build %s stored %d plans holding a size in its unit form, and %s, a copy of %s", v16, len(stored), anchored.name, stored[0].name)
		if !d.stop() {
			t.Fatal("stop the version-16 build")
		}
		d.binary = reader
		d.start()
		schema := readSizeSchema(doc)
		size := schema.attribute(t, "plan_task", "size")
		proof.note("ordinary build %s, over the version-16 build's store, serves block schema version %d: plan_task.size %+v", reader, schema.Version, size)
		if size.Kind != "minutes" || size.Default != nil {
			t.Fatalf("the ordinary build's plan_task.size = %+v, want an optional minutes attribute with no default", size)
		}
		ordinaryRefusesSize(doc, conn, key)
		if size.Since != sizeSince || size.CreatableSince != sizeCreatableSince || schema.Version < size.Since || schema.Version >= size.CreatableSince {
			t.Fatalf("the ordinary build at version %d: plan_task.size %+v, want since %d, at or below the version, and creatable_since %d, above it",
				schema.Version, size, sizeSince, sizeCreatableSince)
		}
		ordinaryReadsStoredSizes(doc, conn, key, stored)
		ordinaryKeepsStoredSizes(doc, conn, key, stored)
		ordinaryKeepsAnchoredSize(doc, conn, key, anchored)

		if !d.stop() {
			t.Fatal("stop the ordinary build before raising its disposable store")
		}
		raiseSizeStore(t, conn, size.CreatableSince)
		d.binary = writer
		d.start()
		requireSizeSchema(doc, size.CreatableSince)
		proof.note("candidate writer %s serves block schema version %d, which creates size", writer, size.CreatableSince)
		plan, sizes := candidateWritesSize(doc, conn, key, cli)

		// The ordinary build reads every version the candidate stored, at its own version over the
		// raised store. It cannot create size, so it writes each size it reads in the form a
		// version-16 build stored (sizeUnitForm), which every build reads, and every read gives the
		// same JSON number.
		if !d.stop() {
			t.Fatal("stop the candidate writer")
		}
		d.binary = reader
		d.start()
		requireSizeSchema(doc, schema.Version)
		for index, held := range sizes {
			what := fmt.Sprintf("the ordinary build's read of the candidate's version %d", index+1)
			read := sizeUnitForm(held)
			version := requireVersionSizes(doc, what, plan, index+1, sizeTask{"a", read, sizeBody})
			if version.Markdown != sizePlan(read) {
				t.Fatalf("%s: markdown = %q, want %q", what, version.Markdown, sizePlan(read))
			}
		}
		proof.note("the ordinary build at version %d reads the %d versions the candidate stored, sizes %q, each written in the stored form", schema.Version, len(sizes), sizes)

		if !d.stop() {
			t.Fatal("stop the ordinary build")
		}
		d.binary = writer
		d.start()
		requireSizeSchema(doc, size.CreatableSince)
	})
	proof.step("c-size-plan", func() {
		r := newOwnerStepsRig(t, proof, d, 1, config.Project{})
		artifact := r.document("plan.md", sizePlan("45"))
		status, body := r.registerPlan(artifact, 1)
		requireSizeRegistration(r, 1, status, body)
		r.openGate(phase.Implementing)
		implementer := r.worker(claim.RoleImplementer)
		_ = implementer.take()
		before := observeSizeRun(r, implementer)
		if before.State != string(supervise.StateWorking) || before.Session == "" || before.Entry == 0 || before.Worker != implementer.token {
			t.Fatalf("the implementer is not held working at an entry of its own claim %s: %+v", implementer.token, before)
		}
		first := requireSizeDocument(r, conn, artifact, 1, "45")
		r.editPlan(artifact, sizeOp("a", "90"), 2)
		second := requireSizeDocument(r, conn, artifact, 2, "90")
		if first.Live.Token == second.Live.Token || strings.Replace(first.Live.Markdown, `size="45"`, `size="90"`, 1) != second.Live.Markdown {
			t.Fatalf("version 2 changes more than task a's size: version 1 %+v, version 2 %+v", first.Live, second.Live)
		}
		status, body = r.registerPlan(artifact, 2)
		if got, want := requireSizeRegistration(r, 2, status, body), []api.RunningStep{{Kind: "step", Place: 1, Role: string(claim.RoleImplementer)}}; !slices.Equal(got, want) {
			t.Fatalf("register_plan of the size-only version names task a running at %+v, want %+v: step 1, the implementer", got, want)
		}
		var registered int
		if err := r.st.Pool().QueryRow(t.Context(), `select max(version) from issue_plans where issue = $1`, r.key).Scan(&registered); err != nil || registered != 2 {
			t.Fatalf("registered plan version = %d, %v; want 2", registered, err)
		}
		// Registration commits before it answers; read the identities at once, then watch the
		// settle interval for a later replacement or a task sent to the agent at work.
		if after := observeSizeRun(r, implementer); !reflect.DeepEqual(after, before) {
			t.Fatalf("the size-only version changed the running task: before %+v, after %+v", before, after)
		}
		select {
		case prompt := <-implementer.prompts:
			t.Fatalf("the size-only version sent the working implementer a task: %q", prompt.Message)
		case <-time.After(liveSettle):
		}
		after := observeSizeRun(r, implementer)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("the size-only version later changed the running task: before %+v, after %+v", before, after)
		}
		r.note("registered version %d; task a's size 45 -> 90; running task before=%+v after=%+v", registered, before, after)
	})
}

// sizeStoredDocument is a plan the version-16 build stored: its id and name, the number of its
// newest version, and its tasks as that version spells them, the first holding a size in that
// build's unit form.
type sizeStoredDocument struct {
	id, name string
	versions int
	tasks    []sizeTask
}

// v16StoresSizes is the version-16 build storing, through its document API on issue, the plans
// whose sizes the ordinary build then reads (stored): stored-plan.md, whose task a holds
// size="90m" and task b none, in one version; and stored-zero.md and stored-big.md, whose task a
// holds size="0m" and size="10001m", counts outside 1..sizeMost that build took, each in a
// document and a second numbered version. It also stores anchored, stored-anchored.md, a copy of
// stored-plan.md in one version, the document the ordinary build's uploads over an open comment
// write (ordinaryKeepsAnchoredSize). Each is stored by v16StoresDocument.
func v16StoresSizes(r *ownerStepsRig, conn *pgx.Conn, issue string) (stored []sizeStoredDocument, anchored sizeStoredDocument) {
	r.t.Helper()
	stored = []sizeStoredDocument{
		{name: "stored-plan.md", versions: 1, tasks: []sizeTask{{"a", "90m", sizeBody}, {"b", "", "Check the change."}}},
		{name: "stored-zero.md", versions: 2, tasks: []sizeTask{{"a", "0m", "Count the minutes."}}},
		{name: "stored-big.md", versions: 2, tasks: []sizeTask{{"a", "10001m", "Count the minutes."}}},
	}
	for index := range stored {
		v16StoresDocument(r, conn, issue, &stored[index])
	}
	anchored = sizeStoredDocument{name: "stored-anchored.md", versions: 1, tasks: []sizeTask{{"a", "90m", sizeBody}, {"b", "", "Check the change."}}}
	v16StoresDocument(r, conn, issue, &anchored)
	return stored, anchored
}

// v16StoresDocument is the version-16 build storing document on issue: its first version, then
// each later one up to document.versions, giving task a new text, and it sets document.id. It
// fails the test unless each stored version holds each task's opening line as it was written, the
// size in the unit form among them.
func v16StoresDocument(r *ownerStepsRig, conn *pgx.Conn, issue string, document *sizeStoredDocument) {
	t := r.t
	t.Helper()
	document.id = r.document(document.name, sizeMarkdown(document.tasks...))
	for version := 2; version <= document.versions; version++ {
		var live sizeText
		if err := r.personRead("/api/v1/artifacts/"+document.id+"/text", &live); err != nil {
			t.Fatalf("the version-16 build's text read of %s: %v", document.name, err)
		}
		document.tasks[0].body = fmt.Sprintf("Count the minutes, version %d.", version)
		status, body := sizeReplace(r, issue, document.name, live.Token, sizeMarkdown(document.tasks...))
		what := fmt.Sprintf("the version-16 build's upload of version %d of %s", version, document.name)
		if got := sizeWritten(r, what, http.StatusCreated, status, body); got != version {
			t.Fatalf("%s stored version %d", what, got)
		}
	}
	for version := 1; version <= document.versions; version++ {
		var markdown string
		if err := conn.QueryRow(t.Context(), `select markdown from artifact_versions where artifact_id = $1 and number = $2`, document.id, version).Scan(&markdown); err != nil {
			t.Fatalf("read version %d of %s from the store: %v", version, document.name, err)
		}
		for _, task := range document.tasks {
			if !strings.Contains(markdown, sizeOpening(task)) {
				t.Fatalf("the version-16 build stored version %d of %s as %q, which does not open task %s as %q", version, document.name, markdown, task.id, sizeOpening(task))
			}
		}
	}
	r.note("the version-16 build stored %s (%s), %d version(s), its task a opening %q", document.name, document.id, document.versions, sizeOpening(document.tasks[0]))
}

// ordinaryRefusesSize is the ordinary build's refusal of a new size on issue, each answer recorded.
// It refuses to add a size, in an edit giving one to the task of a document that holds none and in
// the creation of a document that holds one, and each refusal leaves the document and the issue's
// documents as they were.
func ordinaryRefusesSize(r *ownerStepsRig, conn *pgx.Conn, issue string) {
	t := r.t
	t.Helper()
	plain := r.document("ordinary-size.md", sizePlan(""))
	before := readSizeDocument(r, conn, plain, 1)
	status, body := sizeEdit(r, plain, "a", "90")
	requireSizeRefusal(r, `the ordinary build's edit adding size "90"`, sizeStaged, status, body)
	if after := readSizeDocument(r, conn, plain, 1); !reflect.DeepEqual(after, before) {
		t.Fatalf("the ordinary build's refused edit changed the document: before %+v, after %+v", before, after)
	}
	count := sizeArtifactCount(t, conn, issue)
	status, body = sizeCreate(r, issue, "ordinary-refused.md", sizePlan("90"))
	requireSizeRefusal(r, `the ordinary build's creation of a document holding size "90"`, sizeStaged, status, body)
	if after := sizeArtifactCount(t, conn, issue); after != count {
		t.Fatalf("the ordinary build's refused creation of a size wrote a document: %d documents, then %d", count, after)
	}
}

// ordinaryReadsStoredSizes is the ordinary build's read of what the version-16 build stored on
// issue: each stored plan, stored-plan.md first, reads its sizes as the JSON numbers they count
// through every API read and the daemon's plan read (requireStoredSizes). Then the parse a write
// makes of a document holding each of sizeUnitSpellings, and the creation of one, is refused,
// leaving the issue's documents as they were.
func ordinaryReadsStoredSizes(r *ownerStepsRig, conn *pgx.Conn, issue string, stored []sizeStoredDocument) {
	t := r.t
	t.Helper()
	for _, document := range stored {
		requireStoredSizes(r, document)
	}
	count := sizeArtifactCount(t, conn, issue)
	for index, spelling := range sizeUnitSpellings {
		status, body := sizeRoundTrip(r, sizePlan(spelling))
		requireSizeRefusal(r, fmt.Sprintf("the ordinary build's parse of a document holding size=%q", spelling), sizeRule, status, body)
		status, body = sizeCreate(r, issue, fmt.Sprintf("unit-size-%d.md", index), sizePlan(spelling))
		requireSizeRefusal(r, fmt.Sprintf("the ordinary build's creation of a document holding size=%q", spelling), sizeRule, status, body)
		if after := sizeArtifactCount(t, conn, issue); after != count {
			t.Fatalf("the ordinary build's refused creation holding size=%q wrote a document: %d documents, then %d", spelling, count, after)
		}
	}
}

// ordinaryKeepsStoredSizes is the ordinary build's writes of what the version-16 build stored on
// issue, each answer recorded. An unrelated edit of each stored plan is taken, and its text keeps
// the stored form. In stored-plan.md, whose task a holds 90m and task b none, each write that
// changes a's size to 45 or gives b size 30 is refused, through a whole-document upload, a
// quote-anchored edit rewriting the task, an edit of the task's attributes and an insert of a new
// task holding a size, and so is each write that sets a size to 0 or 10001, each leaving the
// document as it was. A whole-document upload repeating a's size, as 90m and as 90, is taken and a
// keeps 90m; one giving b 90m is refused; the removal of a's size is taken. A Yjs update that sets
// a's size to 45, as a page built at 6cece6d2631c sends it, is stored and versioned as 45m, and
// every read gives 45 (pageGivesSize). The creation of a document holding 90m is refused.
func ordinaryKeepsStoredSizes(r *ownerStepsRig, conn *pgx.Conn, issue string, stored []sizeStoredDocument) {
	t := r.t
	t.Helper()
	for index := range stored {
		document := &stored[index]
		task := &document.tasks[0]
		edited := strings.TrimSuffix(task.body, ".") + ", edited."
		what := fmt.Sprintf("the unrelated edit of %s, which keeps size=%q", document.name, task.size)
		status, body := sizeQuoteEdit(r, document.id, task.body, edited)
		document.versions = sizeWritten(r, what, http.StatusOK, status, body)
		task.body = edited
		requireWrittenSizes(r, conn, what, document.id, document.versions, document.tasks...)
	}

	plan := stored[0]
	a, b := plan.tasks[0], plan.tasks[1]
	held := readSizeDocument(r, conn, plan.id, plan.versions)
	changed := sizeHeld(a.id, a.size)
	for _, write := range []struct {
		what, rule string
		send       func() (int, []byte)
	}{
		{"the whole-document upload changing task a's size to 45", changed, func() (int, []byte) {
			return sizeReplace(r, issue, plan.name, held.Live.Token, sizeMarkdown(withSize(a, "45"), b))
		}},
		{"the quote-anchored edit rewriting task a with size 45", changed, func() (int, []byte) { return sizeRewrite(r, plan.id, withSize(a, "45")) }},
		{"the attribute edit changing task a's size to 45", changed, func() (int, []byte) { return sizeEdit(r, plan.id, a.id, "45") }},
		{"the whole-document upload giving task b size 30", sizeStaged, func() (int, []byte) {
			return sizeReplace(r, issue, plan.name, held.Live.Token, sizeMarkdown(a, withSize(b, "30")))
		}},
		{"the quote-anchored edit rewriting task b with size 30", sizeStaged, func() (int, []byte) { return sizeRewrite(r, plan.id, withSize(b, "30")) }},
		{"the attribute edit giving task b size 30", sizeStaged, func() (int, []byte) { return sizeEdit(r, plan.id, b.id, "30") }},
		{"the insert of a task holding size 30", sizeStaged, func() (int, []byte) { return sizeInsert(r, plan.id, sizeTask{"c", "30", "Add a task."}) }},
		{"the whole-document upload setting task a's size to 0", changed, func() (int, []byte) {
			return sizeReplace(r, issue, plan.name, held.Live.Token, sizeMarkdown(withSize(a, "0"), b))
		}},
		{"the whole-document upload setting task a's size to 10001", changed, func() (int, []byte) {
			return sizeReplace(r, issue, plan.name, held.Live.Token, sizeMarkdown(withSize(a, "10001"), b))
		}},
		{"the attribute edit setting task b's size to 0", sizeStaged, func() (int, []byte) { return sizeEdit(r, plan.id, b.id, "0") }},
		{"the attribute edit setting task b's size to 10001", sizeStaged, func() (int, []byte) { return sizeEdit(r, plan.id, b.id, "10001") }},
	} {
		status, body := write.send()
		requireRefusedUnchanged(r, conn, write.what, write.rule, plan.id, held, status, body)
	}

	current := held
	for _, spelling := range []string{a.size, sizeCount(a.size)} {
		written := withSize(a, spelling)
		written.body = fmt.Sprintf("Make the change, written with the size spelled %s.", spelling)
		what := fmt.Sprintf("the whole-document upload repeating task a's size as %q, which keeps size=%q", spelling, a.size)
		status, body := sizeReplace(r, issue, plan.name, current.Live.Token, sizeMarkdown(written, b))
		plan.versions = sizeWritten(r, what, http.StatusCreated, status, body)
		a.body = written.body
		current = requireWrittenSizes(r, conn, what, plan.id, plan.versions, a, b)
	}
	status, body := sizeReplace(r, issue, plan.name, current.Live.Token, sizeMarkdown(a, withSize(b, a.size)))
	requireRefusedUnchanged(r, conn, fmt.Sprintf("the whole-document upload giving task b, which holds no size, size=%q", a.size), sizeStaged, plan.id, current, status, body)

	status, body = sizeEdit(r, plan.id, a.id, "")
	plan.versions = sizeWritten(r, "the attribute edit removing task a's size", http.StatusOK, status, body)
	a.size = ""
	requireWrittenSizes(r, conn, "the attribute edit removing task a's size", plan.id, plan.versions, a, b)

	plan.versions = pageGivesSize(r, conn, plan.id, plan.versions, a, b)

	count := sizeArtifactCount(t, conn, issue)
	status, body = sizeCreate(r, issue, "new-unit-size.md", sizePlan("90m"))
	requireSizeRefusal(r, `the ordinary build's creation of a document holding size="90m"`, sizeStaged, status, body)
	if after := sizeArtifactCount(t, conn, issue); after != count {
		t.Fatalf("the ordinary build's refused creation holding size=\"90m\" wrote a document: %d documents, then %d", count, after)
	}
}

// sizeAnchoredQuote is the words of task a's text that the comment on stored-anchored.md quotes.
const sizeAnchoredQuote = "Make the change"

// ordinaryKeepsAnchoredSize is the ordinary build's uploads of anchored, stored-anchored.md, a copy
// of stored-plan.md whose task a holds 90m and task b none, once it holds an open comment anchored
// on sizeAnchoredQuote in a's text through POST /api/v1/issues/{key}/comments. An upload over an
// open anchor writes its target into a copy of the document first, where it marks the anchor
// again (docs' ReplaceText). As stored-plan.md's uploads do, two whole-document uploads repeat a's
// size, as 90m and as 90, each also giving task b, a paragraph outside the anchored quote, new
// text. Each is taken, its version holds b's new text and a with size="90m", every read giving
// 90, and the comment stays open and anchored on its quote (requireAnchoredComment).
func ordinaryKeepsAnchoredSize(r *ownerStepsRig, conn *pgx.Conn, issue string, anchored sizeStoredDocument) {
	t := r.t
	t.Helper()
	a, b := anchored.tasks[0], anchored.tasks[1]
	if !strings.Contains(a.body, sizeAnchoredQuote) || strings.Contains(b.body, sizeAnchoredQuote) {
		t.Fatalf("%s's task a reads %q and task b %q: the quote %q must stand in a's text alone", anchored.name, a.body, b.body, sizeAnchoredQuote)
	}
	var comment struct {
		ID string `json:"id"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Is the estimate right?", "anchor": map[string]any{"artifact": anchored.id, "quote": sizeAnchoredQuote}}, http.StatusCreated, &comment)
	requireAnchoredComment(r, "the comment anchored on "+anchored.name, comment.ID)
	var live sizeText
	if err := r.personRead("/api/v1/artifacts/"+anchored.id+"/text?blocks=true", &live); err != nil {
		t.Fatalf("the live text of %s holding the comment: %v", anchored.name, err)
	}
	token := live.Token
	for index, spelling := range []string{a.size, sizeCount(a.size)} {
		b.body = fmt.Sprintf("Check the change, upload %d over the comment.", index+1)
		what := fmt.Sprintf("the whole-document upload of %s, which holds an open comment anchored in task a's text, repeating task a's size as %q and giving task b new text", anchored.name, spelling)
		status, body := sizeReplace(r, issue, anchored.name, token, sizeMarkdown(withSize(a, spelling), b))
		anchored.versions = sizeWritten(r, what, http.StatusCreated, status, body)
		token = requireWrittenSizes(r, conn, what, anchored.id, anchored.versions, a, b).Live.Token
		requireAnchoredComment(r, what, comment.ID)
	}
}

// requireAnchoredComment reads comment id through GET /api/v1/comments/{id} after what, and fails
// the test unless the comment is open and its anchor, not orphaned, quotes sizeAnchoredQuote.
func requireAnchoredComment(r *ownerStepsRig, what, id string) {
	r.t.Helper()
	var read struct {
		Comment struct {
			Resolved bool `json:"resolved"`
			Anchor   *struct {
				Quote    string `json:"quote"`
				Orphaned bool   `json:"orphaned"`
			} `json:"anchor"`
		} `json:"comment"`
	}
	if err := r.personRead("/api/v1/comments/"+id, &read); err != nil {
		r.t.Fatalf("%s: read comment %s: %v", what, id, err)
	}
	anchor := read.Comment.Anchor
	if read.Comment.Resolved || anchor == nil || anchor.Orphaned || anchor.Quote != sizeAnchoredQuote {
		r.t.Fatalf("%s: comment %s reads resolved %t, anchor %+v, want it open and anchored on %q", what, id, read.Comment.Resolved, anchor, sizeAnchoredQuote)
	}
	r.note("%s: comment %s is open, its anchor quoting %q, not orphaned", what, id, anchor.Quote)
}

// sizePageMinutes is the size a page built at 6cece6d2631c gives task a of stored-plan.md through
// the document's room, and sizePageWhat names that update in every note and failure of it.
const (
	sizePageMinutes = 45
	sizePageWhat    = "the Yjs update setting task a's size to 45, as a page built at 6cece6d2631c sends it"
)

// sizeSettleWithin bounds the wait for a document's settlement: a room settles docs.DefaultSettle,
// 2 s, after its last change, and the rest of the bound is a loaded machine's.
const sizeSettleWithin = 30 * time.Second

// pageGivesSize is a page built at 6cece6d2631c setting task a's size to sizePageMinutes in the
// document artifact, whose newest version is version and whose tasks are a, holding no size, and
// b, through the document's room (sizePageSetsSize), as step-records, the person the rig's writes
// name. The ordinary build cannot create size and takes the update all the same: the room checks
// no element of a browser's update, and the settlement writes the size in the stored form. It
// waits for that settlement's version, the next one, and fails the test unless the live text,
// /api/v2's read and that version hold a with size="45m" and b with none, and every API read and
// the daemon's plan read give a's size as 45 (requireWrittenSizes, requireVersionSizes). It
// answers the version.
func pageGivesSize(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, a, b sizeTask) int {
	r.t.Helper()
	answer := sizePageSetsSize(r.t, r.dispatch.base, artifact, "step-records", a.id, sizePageMinutes)
	r.note("%s: the room granted the token %q, task a's size before it was %v, and the room sent: %s",
		sizePageWhat, answer.Scope, answer.Before, strings.Join(answer.Frames, ", "))
	if answer.Before != nil {
		r.t.Fatalf("%s: task a held size %v before the update, want none", sizePageWhat, answer.Before)
	}
	version++
	awaitSizeVersion(r, sizePageWhat, artifact, version)
	a.size = sizeUnitForm(fmt.Sprint(sizePageMinutes))
	requireWrittenSizes(r, conn, sizePageWhat, artifact, version, a, b)
	requireVersionSizes(r, sizePageWhat, artifact, version, a, b)
	return version
}

// awaitSizeVersion waits until the live text of artifact is settled at version or a later one,
// and fails the test, naming its last read, unless it is settled at version itself within
// sizeSettleWithin; what names the write that version holds.
func awaitSizeVersion(r *ownerStepsRig, what, artifact string, version int) {
	r.t.Helper()
	var live sizeText
	var err error
	settled := testwait.Holds(sizeSettleWithin, 100*time.Millisecond, func() bool {
		live = sizeText{}
		err = r.personRead("/api/v1/artifacts/"+artifact+"/text", &live)
		return err == nil && !live.Unsettled && live.Version >= version
	})
	if !settled || live.Version != version {
		r.t.Fatalf("%s: the live text of %s is not settled at version %d within %s: its last read is version %d, unsettled %t (%v): %q",
			what, artifact, version, sizeSettleWithin, live.Version, live.Unsettled, err, live.Markdown)
	}
}

// candidateWritesSize is the candidate writer's part of c-size-document on issue: it creates the
// plan size-values.md with size 90, which cli, the deployed dispatch command where the caller
// names one, reads with doc-read --blocks (readSizeBlocksWithCLI); it gives task a each size of
// sizeChanges in turn through the edit route, reading every version through each API read, and
// then refuses each size of sizeRefused in a replacement of the document's text, in an edit and in
// the creation of another document, leaving the document, its versions and the issue's documents
// as they were. It answers the plan's id and the size of each version it stored, in order.
func candidateWritesSize(r *ownerStepsRig, conn *pgx.Conn, issue, cli string) (string, []string) {
	t := r.t
	t.Helper()
	plan := r.document("size-values.md", sizePlan("90"))
	sizes := []string{"90"}
	latest := requireSizeDocument(r, conn, plan, 1, "90")
	if cli == "" {
		r.note("%s is unset: the deployed dispatch command's doc-read --blocks of the document that holds size=\"90\" was not run, and stays a person's record", sizeDispatchCLIEnv)
	} else {
		readSizeBlocksWithCLI(r, cli, issue, "size-values.md", latest.Listed)
	}
	for _, size := range sizeChanges {
		status, body := sizeEdit(r, plan, "a", size)
		r.note("the candidate's edit giving size %q: HTTP %d %s", size, status, body)
		if status != http.StatusOK {
			t.Fatalf("the candidate's edit giving size %q = %d %s, want 200", size, status, body)
		}
		sizes = append(sizes, size)
		latest = requireSizeDocument(r, conn, plan, len(sizes), size)
	}
	count := sizeArtifactCount(t, conn, issue)
	for index, size := range sizeRefused {
		for _, write := range []struct {
			name string
			send func() (int, []byte)
		}{
			{"the candidate's replacement holding", func() (int, []byte) {
				return sizeReplace(r, issue, "size-values.md", latest.Live.Token, sizePlan(size))
			}},
			{"the candidate's edit giving", func() (int, []byte) { return sizeEdit(r, plan, "a", size) }},
		} {
			status, body := write.send()
			requireRefusedUnchanged(r, conn, fmt.Sprintf("%s size %q", write.name, size), sizeRule, plan, latest, status, body)
		}
		status, body := sizeCreate(r, issue, fmt.Sprintf("refused-size-%d.md", index), sizePlan(size))
		requireSizeRefusal(r, fmt.Sprintf("the candidate's creation holding size %q", size), sizeRule, status, body)
		if after := sizeArtifactCount(t, conn, issue); after != count {
			t.Fatalf("the candidate's refused creation holding size %q wrote a document: %d documents, then %d", size, count, after)
		}
	}
	return plan, sizes
}

// readSizeBlocksWithCLI runs cli, the dispatch command of the release Legion's pods run, as an omp
// session's shell runs it (cliShell) with the running Dispatch's base and agent token:
// `doc-read --issue <issue> --artifact <name> --blocks`. It records the command, its exit status
// and both its streams, and fails the test unless the command exits 0 and prints, for each block
// GET /api/v1/artifacts/{id}/blocks listed, a line whose first word is that block's id.
func readSizeBlocksWithCLI(r *ownerStepsRig, cli, issue, name string, listed []sizeBlock) {
	r.t.Helper()
	args := []string{"doc-read", "--issue", issue, "--artifact", name, "--blocks"}
	shell := cliShell{t: r.t, dir: r.t.TempDir(), session: "ses_size_reader", base: r.dispatch.base, token: r.dispatch.token}
	out, code := shell.run(nil, cli, args...)
	r.note("%s %s: exit %d\nstdout:\n%s\nstderr:\n%s", cli, strings.Join(args, " "), code, out.stdout, out.stderr)
	if code != 0 {
		r.t.Fatalf("the deployed dispatch command's doc-read --blocks of %s exited %d", name, code)
	}
	printed := map[string]bool{}
	for _, line := range strings.Split(string(out.stdout), "\n") {
		if words := strings.Fields(line); len(words) > 0 {
			printed[words[0]] = true
		}
	}
	for _, block := range listed {
		if !printed[block.ID] {
			r.t.Fatalf("the deployed dispatch command's doc-read --blocks of %s prints no line for block %s (%s), which GET /api/v1/artifacts/{id}/blocks lists",
				name, block.ID, block.Type)
		}
	}
}

// requiredSizeInput is the absolute path the environment variable name holds, which must name one.
func requiredSizeInput(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required; see scripts/e2e/plan-task-size.sh", name)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

// sizeAttribute is one attribute of a typed block as GET /api/v1/schema/blocks declares it.
type sizeAttribute struct {
	Kind           string `json:"kind"`
	Since          int    `json:"since"`
	CreatableSince int    `json:"creatable_since"`
	Default        any    `json:"default"`
}

// sizeSchema is the block schema GET /api/v1/schema/blocks serves: its version and each typed
// block's attributes.
type sizeSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name       string                   `json:"name"`
		Attributes map[string]sizeAttribute `json:"attributes"`
	} `json:"types"`
}

// attribute is the attribute name of the typed block block, which the schema must declare.
func (s sizeSchema) attribute(t *testing.T, block, name string) sizeAttribute {
	t.Helper()
	for _, typ := range s.Types {
		if typ.Name == block {
			if attr, ok := typ.Attributes[name]; ok {
				return attr
			}
		}
	}
	t.Fatalf("schema %d declares no %s.%s", s.Version, block, name)
	return sizeAttribute{}
}

// readSizeSchema is the block schema the running Dispatch serves.
func readSizeSchema(r *ownerStepsRig) sizeSchema {
	r.t.Helper()
	var schema sizeSchema
	if err := r.personRead("/api/v1/schema/blocks", &schema); err != nil {
		r.t.Fatal(err)
	}
	return schema
}

// requireSizeSchema fails the test unless the running Dispatch serves block schema version
// version: a candidate writer whose embedded manifest alone was raised serves the store's version,
// since pmdoc.Install reads the store's schema.
func requireSizeSchema(r *ownerStepsRig, version int) {
	r.t.Helper()
	if got := readSizeSchema(r).Version; got != version {
		r.t.Fatalf("Dispatch %s serves block schema version %d, want %d", r.dispatch.binary, got, version)
	}
}

// raiseSizeStore raises every block type of the disposable store to version, as the migration of
// that version's release does, with the update of packages/envoy/cmd/dispatch/older_build_test.go.
func raiseSizeStore(t *testing.T, conn *pgx.Conn, version int) {
	t.Helper()
	result, err := conn.Exec(t.Context(), `update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`, version)
	if err != nil || result.RowsAffected() == 0 {
		t.Fatalf("raise the disposable store's block types to version %d: %v (%d rows)", version, err, result.RowsAffected())
	}
}

// sizeTask is one plan_task block of a plan this driver writes: its id, its size as the block's
// opening line spells it ("" for none), and its text.
type sizeTask struct {
	id, size, body string
}

// withSize is task holding size instead.
func withSize(task sizeTask, size string) sizeTask {
	task.size = size
	return task
}

// sizeCount is the whole number of minutes size spells, as a JSON number and the daemon's plan
// read write it: the digits before the one `m` of the form a version-16 build stored, or the
// digits alone.
func sizeCount(size string) string {
	return strings.TrimSuffix(size, "m")
}

// sizeUnitForm is size as a build that cannot create size writes it: the count followed by one
// `m`, the form a version-16 build stored, or none where size is "".
func sizeUnitForm(size string) string {
	if size == "" {
		return ""
	}
	return sizeCount(size) + "m"
}

// sizeOpening is task's opening line as the plan document writes it, naming sizeSteps.
func sizeOpening(task sizeTask) string {
	attribute := ""
	if task.size != "" {
		attribute = ` size="` + task.size + `"`
	}
	return ":::plan_task{#" + task.id + ` steps="` + sizeSteps + `"` + attribute + "}"
}

// sizeMarkdown is the plan.md of tasks, in order, as the plan document writes them.
func sizeMarkdown(tasks ...sizeTask) string {
	blocks := make([]string, len(tasks))
	for index, task := range tasks {
		blocks[index] = sizeOpening(task) + "\n" + task.body + "\n:::\n"
	}
	return strings.Join(blocks, "\n")
}

// sizePlan is a plan.md whose one task, a, holds size, or none where size is "".
func sizePlan(size string) string {
	return sizeMarkdown(sizeTask{"a", size, sizeBody})
}

// sizeOp is the edit that gives the task block id sizeSteps and size, as the edit route takes a
// typed block's attributes: size as a JSON number where its text is one, and otherwise as the JSON
// string of its text; an empty size gives none, which removes it.
func sizeOp(id, size string) map[string]any {
	attributes := map[string]any{"steps": sizeSteps}
	if size != "" {
		var number json.Number
		if json.Unmarshal([]byte(size), &number) == nil {
			attributes["size"] = number
		} else {
			attributes["size"] = size
		}
	}
	return map[string]any{"op": "retype", "block": id, "type": "plan_task", "attributes": attributes}
}

// sizeEdit is a person's edit of the attributes of the task block id of the document artifact,
// which gives it size (sizeOp).
func sizeEdit(r *ownerStepsRig, artifact, id, size string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, sizeOp(id, size))
}

// sizeQuoteEdit is a person's quote-anchored edit of the document artifact that replaces the text
// find with with.
func sizeQuoteEdit(r *ownerStepsRig, artifact, find, with string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "replace", "find": find, "with": with})
}

// sizeRewrite is a person's quote-anchored edit of the document artifact that rewrites the task
// whose text is task.body, under its own id, as task: a replace of that text whose with is the
// task's whole block.
func sizeRewrite(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeQuoteEdit(r, artifact, task.body, strings.TrimSuffix(sizeMarkdown(task), "\n"))
}

// sizeInsert is a person's insert of task at the end of the document artifact.
func sizeInsert(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "insert", "after": "end", "markdown": sizeMarkdown(task)})
}

// sizeEdits is a person's edit of the document artifact through Dispatch's edit route, with the
// one operation op.
func sizeEdits(r *ownerStepsRig, artifact string, op map[string]any) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]any{op},
	}, "X-Dispatch-User", "step-records")
}

// sizeCreate is a person's upload of markdown as a new document name on issue.
func sizeCreate(r *ownerStepsRig, issue, name, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": name, "content": markdown}, "X-Dispatch-User", "step-records")
}

// sizeReplace is a person's upload of markdown over the document name of issue, replacing its text
// from token, the document's token.
func sizeReplace(r *ownerStepsRig, issue, name, token, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": markdown, "precondition": map[string]string{"document": token},
	}, "X-Dispatch-User", "step-records")
}

// sizeRoundTrip is the parse an upload makes of markdown alone (POST /api/v2/markdown-round-trips),
// which writes nothing and reads markdown as a replacement over a document that already holds what
// markdown holds, so an element this build reads but cannot create yet is no refusal there.
func sizeRoundTrip(r *ownerStepsRig, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v2/markdown-round-trips", map[string]string{"markdown": markdown},
		"X-Dispatch-User", "step-records")
}

// sizeWritten records Dispatch's answer to a write, what, and fails the test unless it is status
// want, answering the number of the version the write stored.
func sizeWritten(r *ownerStepsRig, what string, want, status int, body []byte) int {
	r.t.Helper()
	r.note("%s: HTTP %d %s", what, status, body)
	var answer struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if status != want || json.Unmarshal(body, &answer) != nil || answer.Version == nil || answer.Version.Number < 1 {
		r.t.Fatalf("%s = %d %s, want %d and the version it stored", what, status, body, want)
	}
	return answer.Version.Number
}

// sizeBlock is a block as a read lists it, each typed attribute's value as its raw JSON: a JSON
// number for a size, and a JSON string for every other kind.
type sizeBlock struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
		Kind  string          `json:"kind"`
	} `json:"attributes"`
}

// sizeText is a document's live text as GET /api/v1/artifacts/{id}/text?blocks=true, and /api/v2's
// document read with include=text,blocks, answer it.
type sizeText struct {
	Markdown  string      `json:"markdown"`
	Token     string      `json:"token"`
	Version   int         `json:"version"`
	Unsettled bool        `json:"unsettled"`
	Blocks    []sizeBlock `json:"blocks"`
}

// sizeStored is one stored version as GET /api/v1/artifacts/{id}/versions/{n}?blocks=true answers
// it.
type sizeStored struct {
	Markdown string      `json:"markdown"`
	Number   int         `json:"number"`
	Blocks   []sizeBlock `json:"blocks"`
}

// sizeDocumentObservation is every read of a document and one version of it: the live text (Live),
// /api/v2's document read (Current), GET /api/v1/artifacts/{id}/blocks (Listed), the stored version
// (Stored), every stored version's row (StoredRows) and the daemon's plan read of the version
// (Typed).
type sizeDocumentObservation struct {
	Live       sizeText
	Current    sizeText
	Listed     []sizeBlock
	Stored     sizeStored
	StoredRows string
	Typed      dispatch.DocumentVersion
}

// readSizeDocument reads artifact, and its version, through every read sizeDocumentObservation
// holds, and fails the test unless each read answers that version and the live text is settled.
func readSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int) sizeDocumentObservation {
	r.t.Helper()
	var got sizeDocumentObservation
	for _, read := range []struct {
		path string
		into any
	}{
		{"/api/v1/artifacts/" + artifact + "/text?blocks=true", &got.Live},
		{"/api/v2/artifacts/" + artifact + "?include=text,blocks", &got.Current},
		{"/api/v1/artifacts/" + artifact + "/blocks", &got.Listed},
		{fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifact, version), &got.Stored},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := conn.QueryRow(r.t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('number', number, 'markdown', markdown,
		'document_token', document_token) order by number), '[]'::jsonb)::text from artifact_versions where artifact_id = $1`, artifact).Scan(&got.StoredRows); err != nil {
		r.t.Fatal(err)
	}
	got.Typed = readSizePlan(r, fmt.Sprintf("version %d of %s", version, artifact), artifact, version)
	if got.Stored.Number != version || got.Typed.Version != version || got.Live.Token == "" || got.Live.Unsettled || got.Current.Unsettled {
		r.t.Fatalf("an unsettled or incomplete read of %s at version %d: %+v", artifact, version, got)
	}
	return got
}

// readSizePlan is the daemon's plan read of version of artifact (dispatch.HTTPClient.PlanDocument,
// which decodes Dispatch's answer as versionBlockAnswer), which must succeed; what names the read.
func readSizePlan(r *ownerStepsRig, what, artifact string, version int) dispatch.DocumentVersion {
	r.t.Helper()
	typed, err := dispatch.New(r.dispatch.base, dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(r.t.Context(), artifact, version)
	if err != nil {
		r.t.Fatalf("%s: the daemon's plan read (versionBlockAnswer) of version %d: %v", what, version, err)
	}
	return typed
}

// requireWrittenSizes reads artifact at version, its newest, which a build of this source wrote
// (what names the write), and fails the test unless it is settled at that version, its live text,
// /api/v2's read and the version are the plan sizeMarkdown writes for tasks, the live text,
// /api/v2's read, the blocks read and the version list each task's size as the JSON number it
// counts (requireTaskSizes), and the daemon's plan read holds the same (requireTypedSizes). It
// records the reads and answers them.
func requireWrittenSizes(r *ownerStepsRig, conn *pgx.Conn, what, artifact string, version int, tasks ...sizeTask) sizeDocumentObservation {
	r.t.Helper()
	got := readSizeDocument(r, conn, artifact, version)
	if got.Live.Version != version || got.Current.Version != version || got.Current.Token != got.Live.Token {
		r.t.Fatalf("%s: the live text of %s is not its version %d: %+v", what, artifact, version, got)
	}
	want := sizeMarkdown(tasks...)
	for _, text := range []struct{ read, markdown string }{
		{"the live text", got.Live.Markdown},
		{"/api/v2's document read", got.Current.Markdown},
		{fmt.Sprintf("version %d", version), got.Stored.Markdown},
	} {
		if text.markdown != want {
			r.t.Fatalf("%s: %s of %s = %q, want %q", what, text.read, artifact, text.markdown, want)
		}
	}
	requireTaskSizes(r.t, what+": the live text", got.Live.Blocks, tasks...)
	requireTaskSizes(r.t, what+": /api/v2's document read", got.Current.Blocks, tasks...)
	requireTaskSizes(r.t, what+": GET /api/v1/artifacts/{id}/blocks", got.Listed, tasks...)
	requireTaskSizes(r.t, fmt.Sprintf("%s: version %d", what, version), got.Stored.Blocks, tasks...)
	requireTypedSizes(r.t, what, got.Typed, tasks...)
	r.note("%s: %s version %d holds %s in its text and gives each size as a JSON number in the live text, /api/v2's read, the blocks read, the version read and the daemon's plan read; token %s; stored versions %s",
		what, artifact, version, sizeOpenings(tasks), got.Live.Token, got.StoredRows)
	return got
}

// requireSizeDocument is requireWrittenSizes of the plan sizePlan writes for size.
func requireSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, size string) sizeDocumentObservation {
	r.t.Helper()
	return requireWrittenSizes(r, conn, fmt.Sprintf("version %d of %s", version, artifact), artifact, version, sizeTask{"a", size, sizeBody})
}

// requireStoredSizes reads document, which the version-16 build stored, through each API read that
// lists a block's attributes: the live document's text read with blocks=true, its blocks read and
// /api/v2's document read with include=text,blocks, and, for each version it stored, the version
// reads and the daemon's plan read (requireVersionSizes). It fails the test unless each lists the
// document's tasks with their sizes as the JSON numbers their stored spellings count.
func requireStoredSizes(r *ownerStepsRig, document sizeStoredDocument) {
	r.t.Helper()
	what := fmt.Sprintf("the read of %s, which version 16 stored with size=%q", document.name, document.tasks[0].size)
	var live, current sizeText
	var listed []sizeBlock
	for _, read := range []struct {
		path string
		into any
	}{
		{"/api/v1/artifacts/" + document.id + "/text?blocks=true", &live},
		{"/api/v2/artifacts/" + document.id + "?include=text,blocks", &current},
		{"/api/v1/artifacts/" + document.id + "/blocks", &listed},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
	}
	requireTaskSizes(r.t, what+": its text read", live.Blocks, document.tasks...)
	requireTaskSizes(r.t, what+": /api/v2's document read", current.Blocks, document.tasks...)
	requireTaskSizes(r.t, what+": GET /api/v1/artifacts/{id}/blocks", listed, document.tasks...)
	for version := 1; version <= document.versions; version++ {
		requireVersionSizes(r, what, document.id, version, document.tasks...)
	}
	r.note("%s: the text read, the blocks read, /api/v2's document read, each of its %d version reads and the daemon's plan read of each give %s",
		what, document.versions, sizeCounts(document.tasks))
}

// requireVersionSizes reads version of artifact through GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true, /api/v2's version read with include=blocks and
// the daemon's plan read (readSizePlan), and fails the test unless each holds tasks with their
// sizes as the JSON numbers, and the decimal text, they count; what names the read. It answers the
// version as the first read gives it.
func requireVersionSizes(r *ownerStepsRig, what, artifact string, version int, tasks ...sizeTask) sizeStored {
	r.t.Helper()
	var stored sizeStored
	var current struct {
		Blocks []sizeBlock `json:"blocks"`
	}
	for _, read := range []struct {
		path string
		into any
	}{
		{fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifact, version), &stored},
		{fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks", artifact, version), &current},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
	}
	if stored.Number != version {
		r.t.Fatalf("%s: the read of version %d answers version %d", what, version, stored.Number)
	}
	requireTaskSizes(r.t, fmt.Sprintf("%s: version %d", what, version), stored.Blocks, tasks...)
	requireTaskSizes(r.t, fmt.Sprintf("%s: /api/v2's read of version %d", what, version), current.Blocks, tasks...)
	requireTypedSizes(r.t, fmt.Sprintf("%s: version %d", what, version), readSizePlan(r, what, artifact, version), tasks...)
	return stored
}

// requireTaskSizes fails the test unless blocks list each of tasks once as a plan_task, its size
// of kind minutes and given as the JSON number of minutes its spelling counts (sizeCount), or with
// no size where it holds none.
func requireTaskSizes(t *testing.T, what string, blocks []sizeBlock, tasks ...sizeTask) {
	t.Helper()
	for _, want := range tasks {
		var task *sizeBlock
		for index := range blocks {
			if blocks[index].ID == want.id && blocks[index].Type == "plan_task" {
				if task != nil {
					t.Fatalf("%s lists task %s twice: %+v", what, want.id, blocks)
				}
				task = &blocks[index]
			}
		}
		if task == nil {
			t.Fatalf("%s lists no plan_task %s: %+v", what, want.id, blocks)
		}
		var held json.RawMessage
		for _, attribute := range task.Attributes {
			if attribute.Name != "size" {
				continue
			}
			if attribute.Kind != "minutes" {
				t.Fatalf("%s: task %s's size is of kind %q, want minutes", what, want.id, attribute.Kind)
			}
			held = attribute.Value
		}
		if string(held) != sizeCount(want.size) {
			shown := "none"
			if held != nil {
				shown = "the JSON value " + string(held)
			}
			t.Fatalf("%s: task %s's size is %s, want %s", what, want.id, shown, sizeShown(want.size))
		}
	}
}

// requireTypedSizes fails the test unless the daemon's plan read typed holds tasks alone, each
// with its size as the decimal text of the minutes its spelling counts, or with none.
func requireTypedSizes(t *testing.T, what string, typed dispatch.DocumentVersion, tasks ...sizeTask) {
	t.Helper()
	if len(typed.Blocks) != len(tasks) {
		t.Fatalf("%s: the daemon's plan read holds %+v, want the tasks %+v alone", what, typed, tasks)
	}
	for _, want := range tasks {
		index := slices.IndexFunc(typed.Blocks, func(block dispatch.DocumentBlock) bool { return block.ID == want.id })
		if index < 0 {
			t.Fatalf("%s: the daemon's plan read holds no task %s: %+v", what, want.id, typed)
		}
		held, present := typed.Blocks[index].Attributes["size"]
		if held != sizeCount(want.size) || present != (want.size != "") {
			t.Fatalf("%s: the daemon's plan read holds task %s's size %q (present %t), want %s", what, want.id, held, present, sizeShown(want.size))
		}
	}
}

// sizeShown is size as a failure or a note names it: the JSON number it counts, or none.
func sizeShown(size string) string {
	if size == "" {
		return "none"
	}
	return "the JSON number " + sizeCount(size)
}

// sizeOpenings is each of tasks' opening lines, as a note names them.
func sizeOpenings(tasks []sizeTask) string {
	openings := make([]string, len(tasks))
	for index, task := range tasks {
		openings[index] = sizeOpening(task)
	}
	return strings.Join(openings, " and ")
}

// sizeCounts is each of tasks' sizes, as a note names them.
func sizeCounts(tasks []sizeTask) string {
	counts := make([]string, len(tasks))
	for index, task := range tasks {
		counts[index] = "task " + task.id + "'s size " + sizeShown(task.size)
	}
	return strings.Join(counts, " and ")
}

// requireSizeRefusal records Dispatch's answer to a write, what, and fails the test unless it is
// 400 with a code, naming size and saying rule.
func requireSizeRefusal(r *ownerStepsRig, what, rule string, status int, body []byte) {
	r.t.Helper()
	r.note("%s: HTTP %d %s", what, status, body)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		r.t.Fatalf("%s = %d %s, which is no refusal: %v", what, status, body, err)
	}
	if status != http.StatusBadRequest || refusal.Code == "" || !strings.Contains(refusal.Error, `"size"`) || !strings.Contains(refusal.Error, rule) {
		r.t.Fatalf("%s = %d %s, want 400 naming size and saying %q", what, status, body, rule)
	}
}

// requireRefusedUnchanged is requireSizeRefusal of a write, what, of the document artifact, which
// read as held before it, and fails the test unless the document still reads as held: its live
// text, token and version, its stored versions, every read's attributes and the daemon's plan read.
func requireRefusedUnchanged(r *ownerStepsRig, conn *pgx.Conn, what, rule, artifact string, held sizeDocumentObservation, status int, body []byte) {
	r.t.Helper()
	requireSizeRefusal(r, what, rule, status, body)
	if after := readSizeDocument(r, conn, artifact, held.Stored.Number); !reflect.DeepEqual(after, held) {
		r.t.Fatalf("%s changed the live text, its token or version, the stored versions or the attributes: before %+v, after %+v", what, held, after)
	}
}

// sizeArtifactCount is how many documents issue holds in Dispatch's store.
func sizeArtifactCount(t *testing.T, conn *pgx.Conn, issue string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), `select count(*) from artifacts where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// requireSizeRegistration records register_plan's answer to version of the walk's issue's plan,
// fails the test unless the daemon took that version with task a and its steps, and answers the
// act task a stands at as that answer names it (`running`), none where the task does not run.
func requireSizeRegistration(r *ownerStepsRig, version, status int, body string) []api.RunningStep {
	r.t.Helper()
	r.note("register_plan of version %d: HTTP %d %s", version, status, body)
	if status != http.StatusOK {
		r.t.Fatalf("register_plan of the plan's version %d = %d %s, want 200", version, status, body)
	}
	var got api.PlanRegisterResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		r.t.Fatal(err)
	}
	if got.Plan.Version != version || len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "a" || !slices.Equal(got.Plan.Tasks[0].Steps, strings.Fields(sizeSteps)) {
		r.t.Fatalf("register_plan of version %d took %s, want that version with task a and its steps", version, body)
	}
	return got.Plan.Tasks[0].Running
}

// sizeRunObservation is where task a of the walk's issue stands and who works it: the task's row
// and its steps' rows, the implementer's phase row and entry, the worker its row names, the
// claim's session, state and locator, the step starts, and the runtime's launches of the claim.
type sizeRunObservation struct {
	Task    string
	Steps   string
	Phases  string
	Entry   int64
	Worker  claim.Token
	Session string
	State   string
	Locator string
	Spawn   int
	Resume  int
	Starts  []string
}

// observeSizeRun reads sizeRunObservation of worker, the implementer, from the daemon's store,
// its runtime and its operator API, which must agree with the store.
func observeSizeRun(r *ownerStepsRig, worker *stepClaimant) sizeRunObservation {
	r.t.Helper()
	got := sizeRunObservation{Task: r.taskRow("a"), Spawn: r.launchCount(worker.token, "Spawn"), Resume: r.launchCount(worker.token, "Resume"), Starts: r.stepStarts()}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select coalesce(jsonb_agg(to_jsonb(s) order by position), '[]'::jsonb)::text
		from plan_steps s where issue = $1 and task = 'a'`, r.key).Scan(&got.Steps); err != nil {
		r.t.Fatal(err)
	}
	// An empty claim on the row names the role's own token (record.WorkerClaimOfRow).
	var row record.PhaseRow
	var token string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select to_jsonb(p)::text, entry, step_task, claim from phases p where issue = $1 and role = 'implementer'`, r.key).Scan(&got.Phases, &got.Entry, &row.StepTask, &token); err != nil {
		r.t.Fatal(err)
	}
	row.Claim = claim.Token(token)
	var err error
	if got.Worker, err = record.WorkerClaimOfRow(r.project, r.key, claim.RoleImplementer, row); err != nil {
		r.t.Fatalf("resolve the implementer's worker from its phases row %+v: %v", row, err)
	}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select session, state, coalesce(locator::text, '') from claims where token = $1`, string(worker.token)).Scan(&got.Session, &got.State, &got.Locator); err != nil {
		r.t.Fatal(err)
	}
	view := r.d.claim(worker.token)
	if view.Session != got.Session || view.State != got.State {
		r.t.Fatalf("the operator API and the store differ on the implementer: API %+v, store %+v", view, got)
	}
	return got
}
