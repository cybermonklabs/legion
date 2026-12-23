package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/newerversion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// listedRequirement is a requirement block id whose words follow a list of two items: widened.
func listedRequirement(id, words string) string {
	return ":::requirement{#" + id + "}\nThe rule of " + id + ", " + words + ".\n\n- The first item of " + id + ".\n- The second item of " + id + ".\n:::\n"
}

// repairedRequirement is the requirement id as a repair leaves it: its words, and no list.
func repairedRequirement(id string) string {
	return ":::requirement{#" + id + "}\nThe rule of " + id + ", as the repair left it.\n:::\n"
}

// widenedLossDocument is one document the row writes: its id and its key.
type widenedLossDocument struct{ id, key string }

// newWidenedLossDocument inserts the row of a document of issue whose slug is slug, which holds
// no version yet.
func newWidenedLossDocument(t *testing.T, database *store.Store, issue, slug string) widenedLossDocument {
	t.Helper()
	var document widenedLossDocument
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'WIDE', $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`, issue, slug).Scan(&document.id, &document.key); err != nil {
		t.Fatalf("insert the document %s: %v", slug, err)
	}
	return document
}

// storeVersions stores each of texts as the next version of document, with its live tree, as a
// process of any build leaves a version (newerversion.StoreNewerVersion), and answers the number
// of each.
func storeVersions(t *testing.T, database *store.Store, document widenedLossDocument, texts ...string) []int {
	t.Helper()
	numbers := make([]int, len(texts))
	for i, text := range texts {
		numbers[i] = newerversion.StoreNewerVersion(t, database.Pool, document.id, text)
	}
	return numbers
}

// addRowType adds name to the store as a typed block holding paragraphs, a row alone with no Go
// file changed, at the block schema version this build is built at.
func addRowType(t *testing.T, database *store.Store, name string, position int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('supertag', $1, 'supertag', 'project', 'live',
			jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host', 'version', $2::int, 'position', $3::int),
			now(), '{"kind": "system", "id": "widened-losses-test"}'::jsonb, 0)
	`, name, pmdoc.BuiltSchemaVersion(), position); err != nil {
		t.Fatalf("add the block type %s to the store: %v", name, err)
	}
}

// runWidenedLosses runs `envoy-dispatch widened-losses` with args over databaseURL in this process
// and answers its exit code and what it wrote on stdout and stderr, each logged.
func runWidenedLosses(t *testing.T, databaseURL string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"widened-losses"}, args...),
		envGetter(map[string]string{"DATABASE_URL": databaseURL}), &stdout, &stderr)
	t.Logf("widened-losses %v exited %d:\n%s%s", args, code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// lostLines is each line of a listing that names a lost block: neither an unreadable version's
// nor a settlement's.
func lostLines(listing string) []string {
	var lost []string
	for line := range strings.Lines(listing) {
		line = strings.TrimSuffix(line, "\n")
		if !strings.HasPrefix(line, "unreadable ") && !strings.HasPrefix(line, "settlement owed ") {
			lost = append(lost, line)
		}
	}
	return lost
}

// widened-losses lists each block a version since --since held widened that the document's current
// version lacks, from the versions themselves, whichever process stored the loss. Documents are
// written as the earlier build and an older page leave them: A's requirement loses its list to a
// repair, after a version that edits its words and keeps the list; D's to this build's upload of
// the repair's body, naming the token it replaces, as a repair that reached this release stores
// it; E holds lists in two blocks, and an older page deletes one of them; F never holds a list; G
// keeps its list; H holds, beside a requirement whose list a repair drops, a block of claim, a
// type added to the store as a row, so only the store's schema parses it; I holds a block of
// verdict, a type whose row is deleted before the run; J keeps its list and owes a settlement.
// The schema this process holds is the file's while the command runs, so only the command's own
// install of the store's parses H. The listing names A's, D's, E's and H's lost block, each with
// the newest version that held it widened, and no other block; each version of I is an unreadable
// line; J has a settlement line. A run whose --since is after D's replacement names nothing of D.
// A run with no --since, or one that is no time, is a usage error, and a database with this
// build's migrations still to apply is refused, naming no flag.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema, as the command does.
func TestWidenedLossesListsEachBlockTheCurrentDocumentLacks(t *testing.T) {
	pmdoctest.UseBlockSchema(t, readBlockSchemaFile(t))
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	var started time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('WIDE', 'Widened', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}

	handler := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := signedIn(t, httptest.NewRequest(method, "http://dispatch.test"+path, bytes.NewReader(encoded)), dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response.Body.Bytes()
	}
	var created struct{ Key string }
	if err := json.Unmarshal(call(http.MethodPost, "/api/v1/issues", map[string]string{"project": "WIDE", "title": "Widened losses", "spec": "The spec.\n"}, http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("read the issue: %v", err)
	}
	issue := created.Key
	settled := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			var owed int
			if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
				t.Fatalf("count the documents owing a settlement: %v", err)
			}
			return fmt.Sprintf("%d documents owe a settlement", owed), owed == 0
		})
	}
	latestVersion := func(id string) (int, time.Time) {
		t.Helper()
		var number int
		var at time.Time
		if err := database.Pool.QueryRow(ctx, `
			select number, created_at from artifact_versions where artifact_id = $1::uuid order by number desc limit 1
		`, id).Scan(&number, &at); err != nil {
			t.Fatalf("read the latest version of %s: %v", id, err)
		}
		return number, at
	}

	dText := "D's words.\n\n" + listedRequirement("d-r", "before the repair")
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	if err := json.Unmarshal(call(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "d.md", "content": dText}, http.StatusCreated), &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read D's upload: %v", err)
	}
	settled("D's upload and the spec to settle")
	var d widenedLossDocument
	d.id = uploaded.Artifact.ID
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, d.id).Scan(&d.key); err != nil {
		t.Fatalf("read D's key: %v", err)
	}
	dHeld, _ := latestVersion(d.id)
	var text struct{ Token string }
	if err := json.Unmarshal(call(http.MethodGet, "/api/v1/artifacts/"+d.id+"/text", nil, http.StatusOK), &text); err != nil || text.Token == "" {
		t.Fatalf("read D's token: %v", err)
	}
	call(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "d.md", "content": "D's words.\n\n" + repairedRequirement("d-r"), "precondition": map[string]string{"document": text.Token},
	}, http.StatusCreated)
	settled("D's replacement to settle")
	_, dReplaced := latestVersion(d.id)

	addRowType(t, database, "claim", 99)
	addRowType(t, database, "verdict", 100)
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the schema the store's rows build: %v", err)
	}
	a := newWidenedLossDocument(t, database, issue, "a")
	aVersions := storeVersions(t, database, a,
		"A's words.\n\n"+listedRequirement("a-r", "as first written"),
		"A's words.\n\n"+listedRequirement("a-r", "as edited"),
		"A's words.\n\n"+repairedRequirement("a-r"))
	e := newWidenedLossDocument(t, database, issue, "e")
	eTwo := ":::check{#e-two}\nThe check of E.\n\n- The first step of E.\n- The second step of E.\n:::\n"
	eVersions := storeVersions(t, database, e,
		listedRequirement("e-one", "beside a check")+"\n"+eTwo,
		listedRequirement("e-one", "beside a check"))
	f := newWidenedLossDocument(t, database, issue, "f")
	storeVersions(t, database, f, repairedRequirement("f-r"), "F's words.\n\n"+repairedRequirement("f-r"))
	g := newWidenedLossDocument(t, database, issue, "g")
	storeVersions(t, database, g, listedRequirement("g-r", "as first written"), listedRequirement("g-r", "as edited"))
	h := newWidenedLossDocument(t, database, issue, "h")
	claim := ":::claim{#h-claim}\nThe claim of H.\n:::\n"
	hVersions := storeVersions(t, database, h,
		listedRequirement("h-r", "beside a claim")+"\n"+claim,
		repairedRequirement("h-r")+"\n"+claim)
	i := newWidenedLossDocument(t, database, issue, "i")
	storeVersions(t, database, i, listedRequirement("i-r", "beside a verdict")+"\n:::verdict{#i-verdict}\nThe verdict of I.\n:::\n")
	j := newWidenedLossDocument(t, database, issue, "j")
	storeVersions(t, database, j, listedRequirement("j-r", "owing a settlement"))

	if _, err := pmdoc.SetBlockSchemaForTest(readBlockSchemaFile(t)); err != nil {
		t.Fatalf("put the file's block schema back: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from graph_nodes where kind = 'supertag' and id = 'verdict'`); err != nil {
		t.Fatalf("delete the verdict type's row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into doc_settlements_pending (artifact_id) values ($1::uuid)`, j.id); err != nil {
		t.Fatalf("mark J owing a settlement: %v", err)
	}

	code, listing, _ := runWidenedLosses(t, databaseURL, "--since", started.Format(time.RFC3339Nano))
	if code != 0 {
		t.Fatalf("widened-losses exited %d, want 0", code)
	}
	lost := lostLines(listing)
	want := []string{
		fmt.Sprintf("%s %s a-r v%d", a.id, a.key, aVersions[1]),
		fmt.Sprintf("%s %s d-r v%d", d.id, d.key, dHeld),
		fmt.Sprintf("%s %s e-two v%d", e.id, e.key, eVersions[0]),
		fmt.Sprintf("%s %s h-r v%d", h.id, h.key, hVersions[0]),
	}
	for _, line := range want {
		if !slices.Contains(lost, line) {
			t.Errorf("widened-losses lists no line %q", line)
		}
	}
	for _, line := range lost {
		if !slices.Contains(want, line) {
			t.Errorf("widened-losses lists %q, a block the current document keeps widened or never held so", line)
		}
	}
	unreadable := "unreadable " + i.key + " " + i.id + " v1: "
	if !strings.Contains(listing, "\n"+unreadable) && !strings.HasPrefix(listing, unreadable) {
		t.Errorf("widened-losses prints no line starting %q for I, whose verdict block the store's schema lacks", unreadable)
	}
	if count := strings.Count(listing, "unreadable "); count != 1 {
		t.Errorf("widened-losses prints %d unreadable lines, want I's one", count)
	}
	if owed := "settlement owed " + j.key + " " + j.id + " v1: "; !strings.Contains(listing, owed) {
		t.Errorf("widened-losses prints no line starting %q for J, which owes a settlement", owed)
	}
	if count := strings.Count(listing, "settlement owed "); count != 1 {
		t.Errorf("widened-losses prints %d settlement lines, want J's one", count)
	}

	code, listing, _ = runWidenedLosses(t, databaseURL, "--since", dReplaced.Add(time.Microsecond).Format(time.RFC3339Nano))
	if code != 0 {
		t.Fatalf("widened-losses --since after D's replacement exited %d, want 0", code)
	}
	if strings.Contains(listing, d.id) {
		t.Errorf("widened-losses --since after D's replacement names D, whose versions since hold no list")
	}
	if !slices.Contains(lostLines(listing), want[0]) {
		t.Errorf("widened-losses --since after D's replacement lists no line %q, though A's versions are all since", want[0])
	}

	for _, args := range [][]string{{}, {"--since", "yesterday"}, {"--since", started.Format(time.RFC3339), "A"}} {
		if code, out, _ := runWidenedLosses(t, databaseURL, args...); code != 2 || out != "" {
			t.Errorf("widened-losses %v: exit %d, stdout %q; want exit 2 and nothing on stdout", args, code, out)
		}
	}
	code, out, errOut := runWidenedLosses(t, storetest.Empty(t), "--since", started.Format(time.RFC3339))
	if code != 1 || out != "" || !strings.Contains(errOut, "widened-losses migrates nothing") || strings.Contains(errOut, "--") {
		t.Errorf("widened-losses over a database with every migration still to apply: exit %d, stdout %q, stderr %q; want exit 1, the refusal that says widened-losses migrates nothing, and no flag",
			code, out, errOut)
	}
}
