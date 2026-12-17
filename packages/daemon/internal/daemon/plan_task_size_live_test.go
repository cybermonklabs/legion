//go:build e2e

// The live proof's driver of a plan task's size, its estimate as a whole number of minutes, at the
// size pull request's head: Dispatch reads it from block schema version 16 and creates it from 19,
// this source's version; the plan document writes it as a base-10 integer (size="90"), and each API
// read of a typed block's attributes gives it as a JSON number. A build before 19 reads a size that
// a version-16 build of the release before stored as its total minutes followed by one `m`
// (size="90m") as that count, and a write sets, changes and keeps a size in that build's grammar
// (45m, 2h, 1h30m) and as the plain count (90), which that build refuses, writing each back in that
// form, as the settlement writes a browser's Yjs update, which the room takes unchecked. Legion
// takes a later version of a plan that changes only a running task's size without restarting that
// task. scripts/e2e/plan-task-size.sh builds this driver with `-tags e2e` and owns the nats-server
// it runs against; it starts no database, and the PostgreSQL is the server LEGION_TEST_PG_DSN names.
//
// Dispatch is three real executables the caller builds, run in turn over one disposable database:
// the version-16 build of the release before (6cece6d2631c, sizeV16Env), which stores plans holding
// a size in its unit form; the ordinary build, this source with only its embedded manifest's
// version lowered to the one below size's creatable_since, the build before the raise, whose
// migrations run forward over what that build stored; and the candidate writer, this source's own
// build, before which this driver raises the disposable store's block types to its version, which
// this source's migrations have already done. Once the ordinary build boots,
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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sizeSince and sizeCreatableSince are the block schema versions that read and create a plan
// task's size: every build from 16 reads it, and the build of 19, the version that creates check's
// branches, is the first that creates it, so no build creates a size before every build serving
// the store reads one.
const (
	sizeSince          = 16
	sizeCreatableSince = 19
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
	// sizeHeldRule is the words of Dispatch's refusal of a size no document can hold: one that is
	// no whole number of minutes from 0 to JavaScript's largest safe integer.
	sizeHeldRule = "must be a non-negative safe whole number of minutes"
	// sizeSpellingRule is the words of the ordinary build's refusal of a size that neither the
	// version-16 build's grammar nor the plain count spells.
	sizeSpellingRule = "must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)"
)

// sizeTakenSpellings is each spelling of a size, other than the one a version-16 build stored,
// that the ordinary build takes in a write, as that build takes whole hours and minutes and as the
// candidate writes the plain count, and the stored form it writes it in.
var sizeTakenSpellings = []struct{ written, stored string }{{"1h30m", "90m"}, {"2h", "120m"}, {"90", "90m"}}

// sizeUnreadSpellings is each spelling of a size with a unit that no build of this source reads.
var sizeUnreadSpellings = []string{"90s", "90M"}

// sizeChanges is each size the candidate writer gives task a after it creates the plan with 90,
// in order: a change, the removal (""), then a middle value, the least and the most.
var sizeChanges = []string{"45", "", "120", "1", "10000"}

// sizeRefused is each size every write of the candidate writer must refuse - zero, a sign, more
// than sizeMost, a fraction and a unit no build reads - with the words of the candidate's edit's
// refusal of it (sizeOp). The check of each tree the edit writes reads the value alone, before the
// bound a write is held to: it refuses a value no document can hold, a JSON string (a signed
// count, a duration with a unit) or a JSON number that is negative or a fraction, in
// sizeHeldRule's words, and a count a document can hold that a write may not set, 0 or more than
// sizeMost, in sizeRule's. The parse of a replacement or a creation reads the written text, and
// refuses every size here in sizeRule's words.
var sizeRefused = []struct{ size, editRule string }{
	{"0", sizeRule}, {"-1", sizeHeldRule}, {"+5", sizeHeldRule}, {"10001", sizeRule},
	{"1.5", sizeHeldRule}, {"30s", sizeHeldRule},
}

// sizeWrittenSpellings is each spelling of a size in legion-envoy-v37.0.0's write grammar that the
// candidate writer, which creates size, takes in a write's text, and the plain count the document
// then holds. An edit gives a size as a JSON value, and the candidate refuses one of these as a
// JSON string in sizeHeldRule's words.
var sizeWrittenSpellings = []struct{ written, count string }{{"90m", "90"}, {"1h30m", "90"}, {"2h", "120"}}

// TestPlanTaskSizeLive proves c-size-document's and c-size-plan's parts that a program drives at
// the size pull request's head. The version-16 build stores plans holding size="90m", "0m" and
// "10001m", and a copy of the one holding 90m. The ordinary build reads size, which it does not
// create in the integer form, and writes a size as the version-16 build does: it reads each stored
// size as the JSON number it counts in every API read and the daemon's plan read; it takes a size
// in that build's grammar or as the plain count, in a new document too, and writes it as its count
// followed by one `m`, and refuses every other unit spelling; it keeps a stored size through an
// unrelated edit and a write that repeats it in either spelling, in the copy also beside an open
// comment anchored in the task's text, takes each write that changes a size or gives a task one
// through each write path, 0 and 10001 among them, and takes its removal; it takes a page's Yjs
// update giving a task size 45 and writes it 45m, every read giving 45. The candidate writer
// creates, changes and removes a size, every API read giving it as a JSON number, and the deployed
// dispatch command, where the caller names one, lists every block of the document that holds size
// 90; the writer refuses every value outside 1..sizeMost and every spelling outside its grammar
// with no stored change, takes 90m, 1h30m and 2h in a new document's text as the plain count, and
// the ordinary build then reads every version the writer stored, writing each size in the stored
// form and giving the same number. Over the candidate writer, a plan whose second version changes
// only a running task's size is taken, and the task, its step, its phase entry and its worker stay
// as they were.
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
		ordinaryWritesNewSize(doc, conn)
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

// ordinaryWritesNewSize is the ordinary build's writes of a new size on the walk's issue: an edit
// giving the plain count 90 to the task of a document that holds no size, whose answer it records,
// and the upload of a document whose task holds size="90". Each is taken and writes the size as the
// version-16 build stores one, its count followed by one `m`, and every read of the version it
// stored gives the JSON number 90, each read recorded (requireWrittenSizes).
func ordinaryWritesNewSize(r *ownerStepsRig, conn *pgx.Conn) {
	r.t.Helper()
	plain := r.document("ordinary-size.md", sizePlan(""))
	status, body := sizeEdit(r, plain, "a", "90")
	what := `the ordinary build's edit adding size "90"`
	requireWrittenSizes(r, conn, what, plain, sizeWritten(r, what, http.StatusOK, status, body), sizeTask{"a", "90m", sizeBody})
	created := r.document("ordinary-created.md", sizePlan("90"))
	requireSizeDocument(r, conn, created, 1, "90m")
}

// ordinaryReadsStoredSizes is the ordinary build's read of what the version-16 build stored on
// issue: each stored plan, stored-plan.md first, reads its sizes as the JSON numbers they count
// through every API read and the daemon's plan read (requireStoredSizes). Then the parse a write
// makes of a document holding each of sizeTakenSpellings, and the creation of one, is taken and
// writes the size in its stored form, and each of sizeUnreadSpellings is refused in both, leaving
// the issue's documents as they were.
func ordinaryReadsStoredSizes(r *ownerStepsRig, conn *pgx.Conn, issue string, stored []sizeStoredDocument) {
	t := r.t
	t.Helper()
	for _, document := range stored {
		requireStoredSizes(r, document)
	}
	for index, spelling := range sizeTakenSpellings {
		what := fmt.Sprintf("the ordinary build's parse of a document holding size=%q", spelling.written)
		status, body := sizeRoundTrip(r, sizePlan(spelling.written))
		r.note("%s: HTTP %d %s", what, status, body)
		var parsed struct {
			Markdown string `json:"markdown"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &parsed) != nil || parsed.Markdown != sizePlan(spelling.stored) {
			t.Fatalf("%s = %d %s, want 200 and the markdown %q", what, status, body, sizePlan(spelling.stored))
		}
		created := r.document(fmt.Sprintf("taken-size-%d.md", index), sizePlan(spelling.written))
		requireSizeDocument(r, conn, created, 1, spelling.stored)
	}
	count := sizeArtifactCount(t, conn, issue)
	for index, spelling := range sizeUnreadSpellings {
		status, body := sizeRoundTrip(r, sizePlan(spelling))
		requireSizeRefusal(r, fmt.Sprintf("the ordinary build's parse of a document holding size=%q", spelling), sizeSpellingRule, status, body)
		status, body = sizeCreate(r, issue, fmt.Sprintf("unit-size-%d.md", index), sizePlan(spelling))
		requireSizeRefusal(r, fmt.Sprintf("the ordinary build's creation of a document holding size=%q", spelling), sizeSpellingRule, status, body)
		if after := sizeArtifactCount(t, conn, issue); after != count {
			t.Fatalf("the ordinary build's refused creation holding size=%q wrote a document: %d documents, then %d", spelling, count, after)
		}
	}
}

// ordinaryKeepsStoredSizes is the ordinary build's writes of what the version-16 build stored on
// issue, each answer recorded. An unrelated edit of each stored plan is taken, and its text keeps
// the stored form. In stored-plan.md, whose task a holds 90m and task b none, a whole-document
// upload repeating a's size, as 90m and as 90, is taken and a keeps 90m. Then each write that
// changes a's size or gives b one is taken, as the version-16 build takes it, and writes the size
// as its count followed by one `m`: a whole-document upload, a quote-anchored edit rewriting the
// task (in that build's grammar of hours and minutes), an edit of the task's attributes, an insert
// of a new task holding a size, and the uploads and attribute edits setting a size to 0 and 10001.
// The removal of a's size is taken. A Yjs update that sets a's size to 45, as a page built at
// 6cece6d2631c sends it, is stored and versioned as 45m, and every read gives 45 (pageGivesSize).
// The creation of a document holding 90m is taken and keeps 90m.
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
	current := readSizeDocument(r, conn, plan.id, plan.versions)
	for _, spelling := range []string{a.size, sizeCount(a.size)} {
		written := withSize(a, spelling)
		written.body = fmt.Sprintf("Make the change, written with the size spelled %s.", spelling)
		what := fmt.Sprintf("the whole-document upload repeating task a's size as %q, which keeps size=%q", spelling, a.size)
		status, body := sizeReplace(r, issue, plan.name, current.Live.Token, sizeMarkdown(written, b))
		plan.versions = sizeWritten(r, what, http.StatusCreated, status, body)
		a.body = written.body
		current = requireWrittenSizes(r, conn, what, plan.id, plan.versions, a, b)
	}

	// Each write below is taken, send having set the size each task then holds in the stored form,
	// and the plan's newest version holds those tasks.
	c := sizeTask{"c", "", "Add a task."}
	write := func(what string, want int, send func() (int, []byte)) {
		t.Helper()
		status, body := send()
		plan.versions = sizeWritten(r, what, want, status, body)
		tasks := []sizeTask{a, b}
		if c.size != "" {
			tasks = append(tasks, c)
		}
		current = requireWrittenSizes(r, conn, what, plan.id, plan.versions, tasks...)
	}
	write("the whole-document upload changing task a's size to 45", http.StatusCreated, func() (int, []byte) {
		markdown := sizeMarkdown(withSize(a, "45"), b)
		a.size = "45m"
		return sizeReplace(r, issue, plan.name, current.Live.Token, markdown)
	})
	write("the quote-anchored edit rewriting task a with size 1h30m", http.StatusOK, func() (int, []byte) {
		a.size = "90m"
		return sizeRewrite(r, plan.id, withSize(a, "1h30m"))
	})
	write("the attribute edit changing task a's size to 45", http.StatusOK, func() (int, []byte) {
		a.size = "45m"
		return sizeEdit(r, plan.id, a.id, "45")
	})
	write("the whole-document upload giving task b size 30", http.StatusCreated, func() (int, []byte) {
		markdown := sizeMarkdown(a, withSize(b, "30"))
		b.size = "30m"
		return sizeReplace(r, issue, plan.name, current.Live.Token, markdown)
	})
	write("the quote-anchored edit rewriting task b with size 2h", http.StatusOK, func() (int, []byte) {
		b.size = "120m"
		return sizeRewrite(r, plan.id, withSize(b, "2h"))
	})
	write("the attribute edit giving task b size 30", http.StatusOK, func() (int, []byte) {
		b.size = "30m"
		return sizeEdit(r, plan.id, b.id, "30")
	})
	write("the insert of a task holding size 30", http.StatusOK, func() (int, []byte) {
		c.size = "30m"
		return sizeInsert(r, plan.id, withSize(c, "30"))
	})
	for _, count := range []string{"0", "10001"} {
		write("the whole-document upload setting task a's size to "+count, http.StatusCreated, func() (int, []byte) {
			markdown := sizeMarkdown(withSize(a, count), b, c)
			a.size = count + "m"
			return sizeReplace(r, issue, plan.name, current.Live.Token, markdown)
		})
		write("the attribute edit setting task b's size to "+count, http.StatusOK, func() (int, []byte) {
			b.size = count + "m"
			return sizeEdit(r, plan.id, b.id, count)
		})
	}

	write("the attribute edit removing task a's size", http.StatusOK, func() (int, []byte) {
		a.size = ""
		return sizeEdit(r, plan.id, a.id, "")
	})

	plan.versions = pageGivesSize(r, conn, plan.id, plan.versions, a, b, c)

	created := r.document("new-unit-size.md", sizePlan("90m"))
	requireSizeDocument(r, conn, created, 1, "90m")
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
// others, through the document's room (sizePageSetsSize), as step-records, the person the rig's
// writes name. The room checks no element of a browser's update, and the settlement writes the
// size in the stored form. It waits for that settlement's version, the next one, and fails the
// test unless the live text, /api/v2's read and that version hold a with size="45m" and the others
// as they were, and every API read and the daemon's plan read give a's size as 45
// (requireWrittenSizes, requireVersionSizes). It answers the version.
func pageGivesSize(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, a sizeTask, others ...sizeTask) int {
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
	tasks := append([]sizeTask{a}, others...)
	requireWrittenSizes(r, conn, sizePageWhat, artifact, version, tasks...)
	requireVersionSizes(r, sizePageWhat, artifact, version, tasks...)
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
// the creation of another document, the edit in the words sizeRefused gives it and the others in
// sizeRule's, leaving the document, its versions and the issue's documents as they were. Each of
// sizeWrittenSpellings it takes in the creation of a document, which holds the plain count, and
// refuses as an edit's JSON string in sizeHeldRule's words, leaving size-values.md as it was. It
// answers the plan's id and the size of each version it stored, in order.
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
	for index, refused := range sizeRefused {
		size := refused.size
		for _, write := range []struct {
			name, rule string
			send       func() (int, []byte)
		}{
			{"the candidate's replacement holding", sizeRule, func() (int, []byte) {
				return sizeReplace(r, issue, "size-values.md", latest.Live.Token, sizePlan(size))
			}},
			{"the candidate's edit giving", refused.editRule, func() (int, []byte) { return sizeEdit(r, plan, "a", size) }},
		} {
			status, body := write.send()
			requireRefusedUnchanged(r, conn, fmt.Sprintf("%s size %q", write.name, size), write.rule, plan, latest, status, body)
		}
		status, body := sizeCreate(r, issue, fmt.Sprintf("refused-size-%d.md", index), sizePlan(size))
		requireSizeRefusal(r, fmt.Sprintf("the candidate's creation holding size %q", size), sizeRule, status, body)
		if after := sizeArtifactCount(t, conn, issue); after != count {
			t.Fatalf("the candidate's refused creation holding size %q wrote a document: %d documents, then %d", size, count, after)
		}
	}
	for index, spelling := range sizeWrittenSpellings {
		status, body := sizeEdit(r, plan, "a", spelling.written)
		requireRefusedUnchanged(r, conn, fmt.Sprintf("the candidate's edit giving size %q", spelling.written), sizeHeldRule, plan, latest, status, body)
		created := r.document(fmt.Sprintf("written-size-%d.md", index), sizePlan(spelling.written))
		requireSizeDocument(r, conn, created, 1, spelling.count)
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
// and its steps' rows, the implementer's phase row and run entry, the worker its run names, the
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
	if err := r.st.Pool().QueryRow(r.t.Context(), `select to_jsonb(p)::text from phases p where issue = $1 and role = 'implementer'`, r.key).Scan(&got.Phases); err != nil {
		r.t.Fatal(err)
	}
	run := roleEntryRun(r.t, r.st.Pool(), r.key, claim.RoleImplementer)
	if run.Ref.Task().String() != "a" {
		r.t.Fatalf("the implementer's entry belongs to task %q, want a", run.Ref.Task().String())
	}
	got.Entry, got.Worker = run.Entry.Entry, run.Claim
	if err := r.st.Pool().QueryRow(r.t.Context(), `select session, state, coalesce(locator::text, '') from claims where token = $1`, string(worker.token)).Scan(&got.Session, &got.State, &got.Locator); err != nil {
		r.t.Fatal(err)
	}
	view := r.d.claim(worker.token)
	if view.Session != got.Session || view.State != got.State {
		r.t.Fatalf("the operator API and the store differ on the implementer: API %+v, store %+v", view, got)
	}
	return got
}
