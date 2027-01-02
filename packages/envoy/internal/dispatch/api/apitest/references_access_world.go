package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Client sends one request to a Dispatch server and answers its status, whether the answer carries
// an ETag, and its body: as login, where
// login is not empty, with each field of header beside the request's own. A body of []byte is
// sent as it is, under the Content-Type header names; any other body that is not nil is sent as
// JSON.
type Client interface {
	Do(t testing.TB, method, path string, body any, login string, header http.Header) (status int, tagged bool, response []byte)
}

// ReferencesAccessDatabase is the database a server of a references access world serves, which
// the world writes where the API writes nothing: a *pgxpool.Pool holds it.
type ReferencesAccessDatabase interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// The readers of a references access world, as c-access names them: the first may read the
// private project, is the author of the reserved lens and constraint and is a party of the
// conversations; the second is a full member who may read the public project alone; the third is
// a restricted member the public project's list names. The agent is of a fourth person, who may read
// the private project too and reserved nothing; its token names the public project alone, so it
// reads what the second reader does.
const (
	ReferencesAccessFirstReader  = "alice"
	ReferencesAccessSecondReader = "bob"
	ReferencesAccessThirdReader  = "carol@example.com"
	ReferencesAccessAgentPerson  = "dave"
	ReferencesAccessAgentReader  = "dave's agent for PUB"
)

// ReferencesAccessRead is one read a references access world sends: its name, which says the read,
// its route, the node it reads and its reader, and pairs it with the read of the same name a world
// of the other database sends; the request; whether it is the backlinks read of an issue; whether
// the second reader may read the node it reads; and, of a read the first reader sends, the status
// it answers on the full seed, where she may read every row, so that a read that addresses no node
// fails at once rather than answering every reader alike, and whether that answer carries an ETag, so
// that a client that loses the header fails too. Of names the node or the issue it reads,
// each of which needs a read of the first reader. A read by Windows is every window of one row of
// its list, and one by Pages every page of it, which Send answers as one body. ThirdReaderStatus is
// what a read of a node answers the third reader, who is held to the public project.
type ReferencesAccessRead struct {
	Name              string
	Of                string
	Method            string
	Path              string
	Login             string
	Header            http.Header
	Backlinks         bool
	Readable          bool
	Windows           bool
	Pages             bool
	FirstReaderStatus int
	FirstReaderTagged bool
	ThirdReaderStatus int
}

// Send sends the read and answers its status, whether the answer carries an ETag, and its body. The list a read by windows pages is in the
// order of ids a server assigned, so the row at one offset differs between two databases that hold
// the same rows. Its body is therefore every window's rows together, beside each window's number of
// rows, its total and whether it carries an ETag, from the first offset to the one past the last
// row, and tagged is false. A read by pages goes from its first page to the one without a next, and
// its body is every page's items together, beside each page's number of them and whether it carries
// an ETag: a next holds ids, which differ between two databases that hold the same rows.
func (r ReferencesAccessRead) Send(t testing.TB, client Client) (status int, tagged bool, body []byte) {
	t.Helper()
	if r.Pages {
		return r.sendPages(t, client)
	}
	if !r.Windows {
		return client.Do(t, r.Method, r.Path, nil, r.Login, r.Header)
	}
	var windows struct {
		Items  []json.RawMessage `json:"items"`
		Rows   []int             `json:"rows"`
		Totals []int             `json:"totals"`
		Tagged []bool            `json:"tagged"`
	}
	for offset, total := 0, 0; offset <= total; offset++ {
		status, tagged, body := client.Do(t, r.Method, r.Path+"&limit=1&offset="+strconv.Itoa(offset), nil, r.Login, r.Header)
		if status != http.StatusOK {
			return status, tagged, body
		}
		windows.Tagged = append(windows.Tagged, tagged)
		var window struct {
			Items  []json.RawMessage `json:"items"`
			Limit  int               `json:"limit"`
			Offset int               `json:"offset"`
			Total  int               `json:"total"`
		}
		if err := json.Unmarshal(body, &window); err != nil {
			t.Fatalf("%s: decode the window at %d: %v: %s", r.Name, offset, err, body)
		}
		if window.Limit != 1 || window.Offset != offset {
			t.Fatalf("%s: the window at %d answers limit %d and offset %d", r.Name, offset, window.Limit, window.Offset)
		}
		if offset == 0 {
			total = window.Total
		}
		windows.Items = append(windows.Items, window.Items...)
		windows.Rows, windows.Totals = append(windows.Rows, len(window.Items)), append(windows.Totals, window.Total)
	}
	body, err := json.Marshal(windows)
	if err != nil {
		t.Fatalf("%s: join the windows: %v", r.Name, err)
	}
	return http.StatusOK, false, body
}

func (r ReferencesAccessRead) sendPages(t testing.TB, client Client) (status int, tagged bool, body []byte) {
	t.Helper()
	var pages struct {
		Items  []json.RawMessage `json:"items"`
		Rows   []int             `json:"rows"`
		Tagged []bool            `json:"tagged"`
	}
	for path := r.Path; path != ""; {
		status, tagged, body := client.Do(t, r.Method, path, nil, r.Login, r.Header)
		if status != http.StatusOK {
			return status, tagged, body
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
			Next  string            `json:"next"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("%s: decode the page at %s: %v: %s", r.Name, path, err, body)
		}
		pages.Items, pages.Rows, pages.Tagged = append(pages.Items, page.Items...), append(pages.Rows, len(page.Items)), append(pages.Tagged, tagged)
		path = page.Next
	}
	body, err := json.Marshal(pages)
	if err != nil {
		t.Fatalf("%s: join the pages: %v", r.Name, err)
	}
	return http.StatusOK, false, body
}

// ReferencesAccessWorld is what one seed of c-access wrote into one database: the address each
// labelled node has there, the label of each value its server assigned, and where each labelled
// write began in the database's clock, event log and tuple log.
type ReferencesAccessWorld struct {
	seed            string
	full            *ReferencesAccessWorld
	keys            map[string]string
	documents       map[string]string
	blocks          map[string][]string
	values          map[string]string
	marks           []referencesAccessMark
	citing          map[string][]string
	scalars         map[string]referencesAccessScalar
	scalarTimes     map[time.Time]string
	scalarSequences map[int64]string
	wrote           *sync.Cond

	mu        sync.Mutex
	addresses map[string]string
	stored    map[string]referencesAccessStored
	ended     bool
	finished  bool
}

type referencesAccessMark struct {
	label string
	at    time.Time
	event int64
	tuple int64
}

type referencesAccessStored struct {
	node   graphstore.Node
	tuples []graphstore.Tuple
}

const (
	referencesAccessSeed          = "c-access"
	referencesAuthorHalfSeed      = "c-access, no private project"
	referencesAccessPrivate       = "PRIV"
	ReferencesAccessPublicProject = "PUB"
	referencesAccessSession       = "refs-access-session"
	referencesAccessCommit        = "1111111111111111111111111111111111111111"
	referencesAccessFootnoted     = 16
	referencesAccessCheck         = `run="go test ./..." negative_control="Break the read and watch it fail."`
	referencesAccessCheckOfX      = "xcheck"
	referencesAccessTreeHeader    = "Dispatch-Trees"

	referencesAccessRequirement      = "xneed"
	referencesAccessRequirementBlock = ":::requirement{#" + referencesAccessRequirement + "}\nThe issue read answers.\n:::\n"

	referencesAccessPremortem = "# Pre-mortem\n\n## Verdict (confidence: high)\n\nShip the first slice.\n\n" +
		"## Risk 0, nobody reads it\n\n- **Early warning:** no reader opens it.\n- **Prevention:** link it from X.\n\n" +
		"## What a world-class implementation looks like\n\nOne page.\n\n" +
		"## The smallest first slice that proves the model\n\nOne read.\n"
)

// NewReferencesAccessWorld is the world of c-access's full seed: P, a private project, and PUB, a
// public one, and every row its run names, each in a labelled write of its own, through the API where
// the API writes the row and into the database where it does not.
func NewReferencesAccessWorld() *ReferencesAccessWorld {
	return newReferencesAccessWorld(referencesAccessSeed)
}

// NewReferencesAuthorHalfWorld is the full world of the pair of c-access with no private project: PUB,
// an issue X of it, a constraint and a lens of X the first reader reserves, a requirement of X that
// points at the constraint, an open lens the reserved one triggered, and a comment on X that links to
// both.
func NewReferencesAuthorHalfWorld() *ReferencesAccessWorld {
	return newReferencesAccessWorld(referencesAuthorHalfSeed)
}

func newReferencesAccessWorld(seed string) *ReferencesAccessWorld {
	world := &ReferencesAccessWorld{
		seed: seed, addresses: map[string]string{}, keys: map[string]string{}, documents: map[string]string{}, values: map[string]string{},
		blocks: map[string][]string{}, stored: map[string]referencesAccessStored{}, citing: map[string][]string{},
	}
	world.full, world.wrote = world, sync.NewCond(&world.mu)
	return world
}

// Without is the world of the full world's seed without the rows the second reader may not read: the
// same writes in the same order less each write of such a row, a readable text word for word, a parent
// in P left unset, and a readable lens that stands on a result of P stored with no place. A read of a
// node this world's database does not hold takes its address from the full world.
func (w *ReferencesAccessWorld) Without() *ReferencesAccessWorld {
	without := newReferencesAccessWorld(w.seed)
	without.full = w
	return without
}

// Seed writes the world into the database client's server serves. The seeds of a full world and of the
// world without the second reader's rows run at once, each on its own goroutine: the second takes the
// address of a row only the first writes when the first has written it, labels its values once the first
// is whole, and fails where the first ends without either. So the second never ends unless the full
// world's Seed is called too.
func (w *ReferencesAccessWorld) Seed(t testing.TB, client Client, database ReferencesAccessDatabase) {
	t.Helper()
	defer w.update(func() { w.ended = true })
	s := &referencesAccessSeeder{t: t, client: client, database: database, world: w, without: w.full != w}
	if w.seed == referencesAuthorHalfSeed {
		s.seedAuthorHalf()
	} else {
		s.seedAccess()
	}
	s.finish()
	w.update(func() { w.finished = true })
}

func (w *ReferencesAccessWorld) update(write func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	write()
	w.wrote.Broadcast()
}

func (w *ReferencesAccessWorld) await(held func() bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for !held() && !w.ended {
		w.wrote.Wait()
	}
	return held()
}

type referencesAccessSeeder struct {
	t        testing.TB
	client   Client
	database ReferencesAccessDatabase
	world    *ReferencesAccessWorld
	without  bool
}

func (s *referencesAccessSeeder) seedAccess() {
	s.t.Helper()
	s.project("project PUB", ReferencesAccessPublicProject)
	s.project("project P", referencesAccessPrivate)
	s.write("P made private", false, func() {
		s.exec("make P private", `update projects set owner = $1, visibility = 'private' where key = $2`, ReferencesAccessFirstReader, referencesAccessPrivate)
		s.exec("name the first reader and the agent's person on P's list", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			select $1, 'person', listed.login, jsonb_build_object('kind', 'user', 'id', $2::text) from unnest($3::text[]) listed(login)`,
			referencesAccessPrivate, ReferencesAccessFirstReader, []string{ReferencesAccessFirstReader, ReferencesAccessAgentPerson})
	})
	s.readers(true)
	s.write("session of P", true, func() {
		s.exec("place the session in P", `insert into session_projects (session_id, project_key) values ($1, $2)`, referencesAccessSession, referencesAccessPrivate)
		s.exec("tie the session to the first reader", `insert into session_owners (session_id, login) values ($1, $2)`, referencesAccessSession, ReferencesAccessFirstReader)
	})
	s.write("session pairs filled", false, func() {
		s.exec("mark the session pairs filled", `insert into session_projects_filled default values`)
	})

	s.issue("P1", true, referencesAccessPrivate, "The parent of X", "", "")
	s.issue("P2", true, referencesAccessPrivate, "The parent of Y", "", "")
	s.issue("P3", true, referencesAccessPrivate, "The issue of P that X mentions", "", "")
	s.issue("P4", true, referencesAccessPrivate, "The issue of P whose items mention X", "", "")
	s.issue("P5", true, referencesAccessPrivate, "The parent of the issue whose pre-mortem is converted", "", "")
	s.issue("P6", true, referencesAccessPrivate, "The issue of P its lens stands under", "", "")
	s.issue("R", false, ReferencesAccessPublicProject, "The issue of PUB whose pre-mortem is converted", "P5", "")
	s.issue("S", false, ReferencesAccessPublicProject, "The issue whose document links to a block of P", "", "")
	s.issue("F", false, ReferencesAccessPublicProject, "The issue of the footnoted documents", "", "")
	s.comment("first reader's comment", "R", false, "The first reader writes on PUB before she writes anywhere else.")

	s.document("member of P", true, "P4", "member.md", "# Member\n\nA document of P that X's spec links to.\n")
	s.document("retired document", false, "R", "pre-mortem.md", referencesAccessPremortem)
	s.document("verification of P1", true, "P1", "verification.md", ":::check{#pcheck "+referencesAccessCheck+"}\nThe parent of X answers.\n:::\n")
	s.issue("X", false, ReferencesAccessPublicProject, "The issue read", "P1",
		"# X\n\nIt names "+s.address("P3")+", "+s.address("member of P")+" and "+s.address("retired document")+".\n\n"+
			referencesAccessRequirementBlock)
	s.document("verification of X", false, "X", "verification.md", ":::check{#"+referencesAccessCheckOfX+" "+referencesAccessCheck+"}\nThe issue read answers.\n:::\n")
	s.issue("Y", false, ReferencesAccessPublicProject, "The issue of PUB that mentions X", "P2", "# Y\n\nIt mentions "+s.address("X")+".\n")
	s.issue("child of X", true, referencesAccessPrivate, "The issue of P whose parent is X", "X", "")
	s.issue("P mentions X", true, referencesAccessPrivate, "The issue of P that mentions X", "", "# Mention\n\nIt mentions "+s.address("X")+".\n")
	s.document("notes of P", true, "P4", "notes.md", "# Notes\n\nThese cite "+s.address("X")+".\n")
	s.comment("comment of P", "P4", true, "This comment cites "+s.address("X")+".")
	s.comment("deleted comment of P", "P4", true, "This comment cites "+s.address("X")+" until it is deleted.")
	s.write("deleted comment of P deleted", true, func() {
		s.send("delete the second comment of P", http.MethodDelete, "/api/v1/comments/"+s.id("deleted comment of P"), nil, http.StatusOK)
	})
	s.ask("ask of P", true, "P4", "Does "+s.address("X")+" ship first?", "notes of P", "These cite")
	s.message("message of P", "P4", true, "This message cites "+s.address("X")+".")
	s.message("second message of P", "P4", true, "This message cites "+s.address("X")+" from its block.")
	s.write("component of P", true, func() {
		s.exec("store P's architecture source", `
			insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'example/architecture', 'main', 1, '{"kind":"system","id":"references-access"}')`, referencesAccessPrivate)
		s.exec("store P's architecture snapshot", `insert into architecture_snapshots (id, project_key, commit, files) values (1, $1, 'c1', '{}')`, referencesAccessPrivate)
		s.exec("store P's component", `
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ($1, 'vault', 'The vault', $2, null, 1, 1)`, referencesAccessPrivate, "The vault serves "+s.address("X")+".")
		s.hold("component of P", "dispatch://"+referencesAccessPrivate+"/component/vault")
	})
	s.constraint("constraint of P", "P4", true, map[string]any{"standard": "The vault standard", "reference": "The standard " + s.address("X") + " keeps"})
	s.result("result on the child of X", "child of X", referencesAccessCheckOfX)
	s.result("result on X", "X", "pcheck")
	s.write("direct message", true, func() {
		created := s.send("send the direct message", http.MethodPost, "/api/v1/agents/"+referencesAccessSession+"/messages", map[string]any{
			"body": "This direct message cites " + s.address("X") + ".", "delivery": "btw",
		}, http.StatusCreated)
		id := stringField(s.t, created, "id")
		s.value(id, "direct message")
		s.hold("direct message", "dispatch://"+s.world.keys["X"]+"/message/"+id)
	})
	s.write("conversation file", true, func() {
		body, contentType, err := MultipartUpload(map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("Notes of the conversation.\n"))
		if err != nil {
			s.t.Fatal(err)
		}
		uploaded := s.sendWith("upload the conversation's file", http.MethodPost, "/api/v1/agents/"+referencesAccessSession+"/artifacts",
			body.Bytes(), http.Header{"Content-Type": {contentType}}, http.StatusCreated)
		artifact := objectField(s.t, uploaded, "artifact")
		id, slug := stringField(s.t, artifact, "id"), stringField(s.t, artifact, "slug")
		s.value(id, "conversation file")
		s.world.documents["conversation file"] = id
		s.hold("conversation file", "dispatch://agent/"+referencesAccessSession+"/artifact/"+slug)
	})

	s.document("pointers", false, "S", "pointers.md", "# Pointers\n\nIt cites "+s.blockAddress("notes of P")+".\n")
	s.blockAddress("pointers")
	s.document("crossing", false, "S", "crossing.md", "# Crossing\n\nIt cites "+s.world.readAddress("requirement of X")+".\n")

	s.reservedItems()
	s.lensOnHiddenResult()

	s.write("retired document converted into a lens of R", false, func() {
		converted := s.send("convert R's pre-mortem", http.MethodPost,
			"/api/v1/issues/"+s.world.keys["R"]+"/artifacts/"+s.id("retired document")+"/premortem-convert",
			map[string]any{"prevented_by": []map[string]any{{"risk": 0, "checks": []string{}, "reason": "No check covers it."}}}, http.StatusOK)
		s.holdAddress("lens of R", stringField(s.t, objectField(s.t, converted, "lens"), "address"))
		risks, _ := converted["risks"].([]any)
		if len(risks) != 1 {
			s.t.Fatalf("the conversion of R's pre-mortem wrote the risks %v, want one", risks)
		}
		risk, _ := risks[0].(map[string]any)
		s.holdAddress("risk of R", stringField(s.t, risk, "address"))
	})
	s.lens("lens of P", true, "P6", map[string]any{"findings": []string{"The finding of P."}})
	s.write("risk of P", true, func() {
		created := s.send("write the risk of P", http.MethodPost, "/api/v1/issues/"+s.world.keys["P6"]+"/risks", map[string]any{
			"lens": s.address("lens of P"), "heading": "The vault opens", "early_warning": "The vault hums", "prevention": "Lock the vault",
		}, http.StatusCreated)
		s.holdStored("risk of P", graphstore.KindRisk, stringField(s.t, created, "id"))
	})
	s.placelessProjects()

	for number := 1; number <= referencesAccessFootnoted; number++ {
		name := "footnoted " + strconv.Itoa(number)
		s.document(name, false, "F", "footnoted-"+strconv.Itoa(number)+".md", footnoted(s.address("X"), name))
	}
	s.document("footnoted of P", true, "P4", "footnoted.md", footnoted(s.address("X"), "footnoted of P"))

	s.ask("followed ask", false, "X", "Who follows "+s.address("Y")+"?", "", "")
	s.write("followed ask followed by the session of P", true, func() {
		s.send("follow the ask", http.MethodPut, "/api/v1/asks/"+s.id("followed ask")+"/followers/"+referencesAccessSession, nil, http.StatusNoContent)
	})
	s.message("message on X", "X", false, "This message names "+s.address("Y")+".")
	s.linkingComment("comment that links the hidden nodes", "conversation file", "direct message", "component of P", "constraint of P", "Y")
	s.linkingComment("comment that links the reserved items", "reserved constraint", "reserved lens")
}

func (s *referencesAccessSeeder) placelessProjects() {
	s.t.Helper()
	const placed, risk, free = "constraint of P with no project", "risk of P with no project", "constraint that stands on nothing"
	unproject := func(label, kind string) {
		s.exec("take the project from the "+label, `update graph_nodes set project_key = null where kind = $1 and id = $2`, kind, s.id(label))
	}
	points := func(label, kind, tuple, toKind, toID string, asserted bool) {
		s.exec("write what the "+label+" points at", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, $3, $4, $5, at, who, source_event, $6
			from graph_tuples where from_kind = $1 and from_id = $2 and kind = '`+graphstore.TuplePartOf+`' order by seq limit 1`,
			kind, s.id(label), tuple, toKind, toID, asserted)
	}
	x := s.world.keys["X"]
	s.constraint(placed, "P4", true, map[string]any{"standard": "The unplaced standard of P", "reference": "Its notes"})
	s.write(placed+", without it", true, func() {
		unproject(placed, graphstore.KindConstraint)
		points(placed, graphstore.KindConstraint, graphstore.TuplePartOf, graphstore.KindIssue, x, true)
	})
	s.write(risk, true, func() {
		created := s.send("write the "+risk, http.MethodPost, "/api/v1/issues/"+s.world.keys["P6"]+"/risks", map[string]any{
			"lens": s.address("lens of P"), "heading": "The vault floods", "early_warning": "The vault drips", "prevention": "Drain the vault",
		}, http.StatusCreated)
		s.holdStored(risk, graphstore.KindRisk, stringField(s.t, created, "id"))
		unproject(risk, graphstore.KindRisk)
		points(risk, graphstore.KindRisk, graphstore.TuplePreventedBy, refs.BlockNodeKind, s.checkOfX(), true)
	})
	s.constraint(free, "X", false, map[string]any{"standard": "The unplaced standard", "reference": "Its notes"})
	s.write(free+", without its place", false, func() {
		unproject(free, graphstore.KindConstraint)
		points(free, graphstore.KindConstraint, graphstore.TuplePartOf, graphstore.KindIssue, x, false)
	})
}

func (s *referencesAccessSeeder) checkOfX() string {
	s.t.Helper()
	var node string
	if err := s.database.QueryRow(s.t.Context(), `select node_id from document_blocks where artifact_id = $1::uuid and block_id = $2`,
		s.world.documents["verification of X"], referencesAccessCheckOfX).Scan(&node); err != nil {
		s.t.Fatalf("read the node of X's check: %v", err)
	}
	return node
}

func (s *referencesAccessSeeder) linkingComment(label string, linked ...string) {
	s.t.Helper()
	addresses := make([]string, len(linked))
	for index, label := range linked {
		addresses[index] = s.address(label)
	}
	s.comment(label, "X", false, "See "+strings.Join(addresses, ", ")+".")
}

func (s *referencesAccessSeeder) seedAuthorHalf() {
	s.t.Helper()
	s.project("project PUB", ReferencesAccessPublicProject)
	s.readers(false)
	s.issue("X", false, ReferencesAccessPublicProject, "The issue read", "", "# X\n\n"+referencesAccessRequirementBlock)
	s.comment("first reader's comment", "X", false, "The first reader writes before she reserves anything.")
	s.reservedItems()
	s.linkingComment("comment that links the reserved items", "reserved constraint", "reserved lens")
}

func (s *referencesAccessSeeder) reservedItems() {
	s.t.Helper()
	s.constraint("reserved constraint", "X", true, map[string]any{
		"standard": "The first reader's own rule", "reference": "Her notes", "visibility": graphstore.VisibilityAuthor,
	})
	s.write("requirement of X points at the reserved constraint", true, func() {
		s.send("point X's requirement at the reserved constraint", http.MethodPost,
			"/api/v1/issues/"+s.world.keys["X"]+"/nodes/"+url.PathEscape(s.world.keys["X"]+"/spec#"+referencesAccessRequirement)+"/pointers",
			map[string]any{"kind": graphstore.TupleConstrainedBy, "action": "append", "to": s.address("reserved constraint")}, http.StatusOK)
	})
	s.lens("reserved lens", true, "X", map[string]any{"visibility": graphstore.VisibilityAuthor, "findings": []string{"The reserved finding."}})
	triggered := map[string]any{}
	if !s.without {
		triggered["triggered_by"] = s.address("reserved lens")
	}
	s.lens("triggered lens", false, "X", triggered)
}

func (s *referencesAccessSeeder) lensOnHiddenResult() {
	s.t.Helper()
	const label = "lens on the result"
	if !s.without {
		s.lens(label, false, "X", map[string]any{"on": s.address("result on the child of X"), "findings": []string{"The finding on the result."}})
		finding := s.address(label + "'s finding")
		lens := s.readStored(graphstore.KindLens, s.id(label))
		block := s.readStored(refs.BlockNodeKind, graphstore.FindingID(s.id(label), finding[strings.LastIndex(finding, "#b-")+3:]))
		s.world.update(func() { s.world.stored[label], s.world.stored[label+"'s finding"] = lens, block })
		return
	}
	s.write(label, false, func() {
		var nodes []graphstore.Node
		var tuples []graphstore.Tuple
		for _, label := range []string{label, label + "'s finding"} {
			var held referencesAccessStored
			if !s.world.full.await(func() bool {
				var found bool
				held, found = s.world.full.stored[label]
				return found
			}) {
				s.t.Fatalf("the full seed ended with no stored row of %s", label)
			}
			held.node.MadeAt, held.node.SourceEvent = s.at(), graphstore.NoEvent
			nodes = append(nodes, held.node)
			for _, tuple := range held.tuples {
				if tuple.ToKind != refs.ResultNodeKind {
					tuple.At, tuple.SourceEvent = s.at(), graphstore.NoEvent
					tuples = append(tuples, tuple)
				}
			}
			s.hold(label, s.address(label))
		}
		tx := s.begin("store the lens with no place")
		defer tx.Rollback(s.t.Context())
		if err := graphstore.Write(s.t.Context(), tx, nodes, tuples); err != nil {
			s.t.Fatalf("store the lens with no place: %v", err)
		}
		s.commit(tx, "store the lens with no place")
	})
}

func footnoted(issue, name string) string {
	return "# " + name + "\n\nIt cites " + issue + ".[^note]\n\n[^note]: The note of " + name + ".\n"
}

func (s *referencesAccessSeeder) finish() {
	s.t.Helper()
	world := s.world
	s.labelBlocks()
	if s.without && !world.full.await(func() bool { return world.full.finished }) {
		s.t.Fatal("the full seed ended before it was whole")
	}
	world.scalars = scalarsFromInventory(s.inventoryScalars())
}

func (s *referencesAccessSeeder) write(label string, hidden bool, write func()) {
	s.t.Helper()
	if hidden && s.without {
		return
	}
	s.world.marks = append(s.world.marks, s.markAt(label))
	write()
}

func (s *referencesAccessSeeder) markAt(label string) referencesAccessMark {
	s.t.Helper()
	mark := referencesAccessMark{label: label}
	if err := s.database.QueryRow(s.t.Context(), `select clock_timestamp(), coalesce((select max(id) from events), 0), coalesce((select max(seq) from graph_tuples), 0)`).Scan(&mark.at, &mark.event, &mark.tuple); err != nil {
		s.t.Fatalf("read where %s begins: %v", label, err)
	}
	return mark
}

func (s *referencesAccessSeeder) at() time.Time {
	return s.world.marks[len(s.world.marks)-1].at
}

func (s *referencesAccessSeeder) readers(third bool) {
	s.t.Helper()
	s.write("readers", false, func() {
		s.exec("record the full members", `
			insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'full') on conflict (email) do nothing`,
			ReferencesAccessFirstReader, ReferencesAccessSecondReader, ReferencesAccessAgentPerson)
		if !third {
			return
		}
		s.exec("record the third reader", `
			insert into people (email, member_kind) values ($1, 'restricted')
			on conflict (email) do update set member_kind = excluded.member_kind`, ReferencesAccessThirdReader)
		s.exec("name the third reader on PUB's list", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))`,
			ReferencesAccessPublicProject, ReferencesAccessThirdReader, ReferencesAccessFirstReader)
	})
}

func (s *referencesAccessSeeder) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.database.Exec(s.t.Context(), sql, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *referencesAccessSeeder) begin(what string) pgx.Tx {
	s.t.Helper()
	tx, err := s.database.Begin(s.t.Context())
	if err != nil {
		s.t.Fatalf("begin %s: %v", what, err)
	}
	return tx
}

func (s *referencesAccessSeeder) commit(tx pgx.Tx, what string) {
	s.t.Helper()
	if err := tx.Commit(s.t.Context()); err != nil {
		s.t.Fatalf("commit %s: %v", what, err)
	}
}

func (s *referencesAccessSeeder) send(what, method, path string, body any, want int) map[string]any {
	s.t.Helper()
	return s.sendWith(what, method, path, body, nil, want)
}

func (s *referencesAccessSeeder) sendWith(what, method, path string, body any, header http.Header, want int) map[string]any {
	s.t.Helper()
	status, _, response := s.client.Do(s.t, method, path, body, ReferencesAccessFirstReader, header)
	if status != want {
		s.t.Fatalf("%s: %s %s answered %d %s, want %d", what, method, path, status, response, want)
	}
	decoded := map[string]any{}
	if len(bytes.TrimSpace(response)) > 0 {
		if err := json.Unmarshal(response, &decoded); err != nil {
			s.t.Fatalf("%s: decode %s: %v", what, response, err)
		}
	}
	return decoded
}

func stringField(t testing.TB, object map[string]any, name string) string {
	t.Helper()
	value, ok := object[name].(string)
	if !ok || value == "" {
		t.Fatalf("the answer holds no %s: %v", name, object)
	}
	return value
}

func objectField(t testing.TB, object map[string]any, name string) map[string]any {
	t.Helper()
	value, ok := object[name].(map[string]any)
	if !ok {
		t.Fatalf("the answer holds no %s: %v", name, object)
	}
	return value
}

func (s *referencesAccessSeeder) value(value, label string) {
	s.world.values[value] = "{" + label + "}"
}

func (s *referencesAccessSeeder) hold(label, address string) {
	s.world.update(func() { s.world.addresses[label] = address })
}

func (s *referencesAccessSeeder) address(label string) string {
	s.t.Helper()
	address := s.world.address(label)
	if address == "" {
		s.t.Fatalf("no seed of %s holds %s", s.world.seed, label)
	}
	return address
}

func (s *referencesAccessSeeder) id(label string) string {
	s.t.Helper()
	address := s.address(label)
	return address[strings.LastIndex(address, "/")+1:]
}

func (s *referencesAccessSeeder) project(label, key string) {
	s.t.Helper()
	s.write(label, false, func() {
		s.send("create "+label, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": label}, http.StatusCreated)
	})
}

func (s *referencesAccessSeeder) issue(label string, hidden bool, project, title, parent, text string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		body := map[string]any{"project": project, "title": title, "force": true}
		if key, held := s.world.keys[parent]; held {
			body["parent"] = key
		}
		if text != "" {
			body["spec"] = text
		}
		created := s.send("create "+label, http.MethodPost, "/api/v2/issues", body, http.StatusCreated)
		key := stringField(s.t, created, "key")
		s.world.keys[label] = key
		s.value(key, label)
		s.hold(label, "dispatch://"+key)
		if spec, _ := created["primary_artifact_id"].(string); spec != "" {
			s.value(spec, label+"'s spec")
			s.world.documents[label+"'s spec"] = spec
			s.cites(label+"'s spec", hidden, text)
			s.hold(label+"'s spec", "dispatch://"+key+"/spec")
		}
	})
}

func (s *referencesAccessSeeder) document(label string, hidden bool, issue, name, content string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		key := s.world.keys[issue]
		uploaded := s.send("upload "+label, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
			map[string]any{"name": name, "content": content}, http.StatusCreated)
		artifact := objectField(s.t, uploaded, "artifact")
		id := stringField(s.t, artifact, "id")
		s.value(id, label)
		s.world.documents[label] = id
		s.hold(label, "dispatch://"+key+"/artifact/"+stringField(s.t, artifact, "slug"))
		s.cites(label, hidden, content)
	})
}

func (s *referencesAccessSeeder) cites(label string, hidden bool, text string) {
	for _, issue := range []string{"X", "Y"} {
		key, held := s.world.keys[issue]
		if !hidden && held && regexp.MustCompile(`dispatch://`+key+`(?:[^-/#@0-9A-Za-z]|$)`).MatchString(text) {
			s.world.citing[issue] = append(s.world.citing[issue], "{"+label+"}")
		}
	}
}

func (s *referencesAccessSeeder) holdItem(label, kind, issue, id string) {
	s.value(id, label)
	s.hold(label, "dispatch://"+s.world.keys[issue]+"/"+kind+"/"+id)
}

func (s *referencesAccessSeeder) holdStored(label, kind, id string) {
	s.value(id, label)
	s.hold(label, refs.StoreRef(kind, id))
}

func (s *referencesAccessSeeder) holdAddress(label, address string) {
	s.value(address[strings.LastIndex(address, "/")+1:], label)
	s.hold(label, address)
}

func (s *referencesAccessSeeder) comment(label, issue string, hidden bool, body string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		created := s.send("write "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/comments", map[string]any{"body": body}, http.StatusCreated)
		s.holdItem(label, "comment", issue, stringField(s.t, created, "id"))
		s.cites(label, hidden, body)
	})
}

func (s *referencesAccessSeeder) message(label, issue string, hidden bool, body string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		created := s.send("write "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/messages", map[string]any{"body": body}, http.StatusCreated)
		s.holdItem(label, "message", issue, stringField(s.t, created, "id"))
		s.cites(label, hidden, body)
	})
}

func (s *referencesAccessSeeder) result(label, issue, check string) {
	s.t.Helper()
	s.write(label, true, func() {
		recorded := s.send("record "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/results", map[string]any{
			"check": check, "verdict": "pass", "commit": referencesAccessCommit, "negative_control": "Broke the read and the run failed.",
		}, http.StatusCreated)
		s.holdStored(label, "result", stringField(s.t, objectField(s.t, recorded, "result"), "id"))
	})
}

func (s *referencesAccessSeeder) ask(label string, hidden bool, issue, question, anchor, quote string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		input := map[string]any{"question": question}
		if anchor != "" {
			input["anchor"] = map[string]any{"artifact": s.world.documents[anchor], "quote": quote}
		}
		created := s.send("open "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/asks", input, http.StatusCreated)
		s.holdItem(label, "ask", issue, stringField(s.t, created, "id"))
		s.cites(label, hidden, question)
	})
}

func (s *referencesAccessSeeder) constraint(label, issue string, hidden bool, input map[string]any) {
	s.t.Helper()
	s.write(label, hidden, func() {
		created := s.send("write "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/constraints", input, http.StatusCreated)
		s.holdStored(label, graphstore.KindConstraint, stringField(s.t, created, "id"))
	})
}

func (s *referencesAccessSeeder) lens(label string, hidden bool, issue string, input map[string]any) {
	s.t.Helper()
	s.write(label, hidden, func() {
		key := s.world.keys[issue]
		body := map[string]any{"on": "dispatch://" + key, "kind": graphstore.LensKindPreMortem}
		maps.Copy(body, input)
		invoked := s.send("invoke "+label, http.MethodPost, "/api/v1/issues/"+key+"/lenses", body, http.StatusCreated)
		s.holdStored(label, graphstore.KindLens, stringField(s.t, invoked, "id"))
		findings, _ := invoked["findings"].([]any)
		if wrote, _ := body["findings"].([]string); len(findings) != len(wrote) || len(findings) > 1 {
			s.t.Fatalf("%s answers the findings %v, want those of %v, one at most", label, findings, body)
		}
		for _, finding := range findings {
			finding, _ := finding.(map[string]any)
			s.value(stringField(s.t, finding, "block_id"), label+"'s finding")
			s.hold(label+"'s finding", stringField(s.t, finding, "address"))
		}
	})
}

func (s *referencesAccessSeeder) readStored(kind, id string) referencesAccessStored {
	s.t.Helper()
	ctx := s.t.Context()
	tx := s.begin("read the stored " + kind)
	defer tx.Rollback(ctx)
	node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
	if err != nil || !found {
		s.t.Fatalf("read the %s %s: found=%t err=%v", kind, id, found, err)
	}
	rows, err := tx.Query(ctx, `
		select kind, to_kind, to_id, who, asserted from graph_tuples
		where from_kind = $1 and from_id = $2
		order by seq`, kind, id)
	if err != nil {
		s.t.Fatalf("read the facts of the %s %s: %v", kind, id, err)
	}
	defer rows.Close()
	held := referencesAccessStored{node: node}
	for rows.Next() {
		tuple := graphstore.Tuple{FromKind: kind, FromID: id}
		var who []byte
		if err := rows.Scan(&tuple.Kind, &tuple.ToKind, &tuple.ToID, &who, &tuple.Asserted); err != nil {
			s.t.Fatalf("read a fact of the %s %s: %v", kind, id, err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			s.t.Fatalf("decode the writer of a fact of the %s %s: %v", kind, id, err)
		}
		if graphstore.IsBaseAttribute(tuple.Kind) {
			continue
		}
		held.tuples = append(held.tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the facts of the %s %s: %v", kind, id, err)
	}
	return held
}

func (s *referencesAccessSeeder) citingBlock(document string) string {
	s.t.Helper()
	var node string
	if err := s.database.QueryRow(s.t.Context(), `
		select string_agg(distinct from_node, ' ') from block_refs where artifact_id = $1::uuid`, s.world.documents[document]).Scan(&node); err != nil {
		s.t.Fatalf("read the block of %s that links: %v", document, err)
	}
	if node == "" || strings.Contains(node, " ") {
		s.t.Fatalf("the blocks of %s that link are %q, want one", document, node)
	}
	return node
}

func (s *referencesAccessSeeder) blockAddress(document string) string {
	s.t.Helper()
	if s.world.documents[document] == "" {
		return s.address(document + " block")
	}
	node := s.citingBlock(document)
	address := refs.BlockRef(s.address(document), node[strings.LastIndex(node, "#")+1:])
	s.hold(document+" block", address)
	return address
}

func (s *referencesAccessSeeder) labelBlocks() {
	s.t.Helper()
	tx := s.begin("read the blocks of the seed")
	defer tx.Rollback(s.t.Context())
	for label, document := range s.world.documents {
		s.labelRows(tx, label, `
			select block_id, (row_number() over (order by excerpt, type, block_id) - 1)::integer as rank
			from document_blocks where artifact_id = $1::uuid order by rank`, document)
	}
	for label, address := range s.world.addresses {
		id := address[strings.LastIndex(address, "/")+1:]
		switch {
		case strings.Contains(address, "/comment/"):
			s.labelRows(tx, label, `select block_id, coalesce(position, -1) from comment_blocks where comment_id = $1::uuid order by position nulls last, block_id`, id)
		case strings.Contains(address, "/message/"):
			s.labelRows(tx, label, `select block_id, coalesce(position, -1) from message_blocks where message_id = $1::uuid order by position nulls last, block_id`, id)
		case strings.Contains(address, "/ask/"):
			s.labelRows(tx, label, `select block_id, coalesce(position, -1) from ask_blocks where ask_id = $1::uuid order by position nulls last, block_id`, id)
		}
	}
}

func (s *referencesAccessSeeder) labelRows(tx pgx.Tx, label, sql, id string) {
	s.t.Helper()
	rows, err := tx.Query(s.t.Context(), sql, id)
	if err != nil {
		s.t.Fatalf("read the blocks of %s: %v", label, err)
	}
	defer rows.Close()
	for rows.Next() {
		var block string
		var position int
		if err := rows.Scan(&block, &position); err != nil {
			s.t.Fatalf("read a block of %s: %v", label, err)
		}
		s.world.blocks[label] = append(s.world.blocks[label], block)
		if referencesAccessUUID.MatchString(block) {
			s.value(block, label+" block "+strconv.Itoa(position))
		}
	}
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the blocks of %s: %v", label, err)
	}
}

func (w *ReferencesAccessWorld) address(label string) string {
	address, held := w.addresses[label]
	if !held && w.full != w {
		w.full.await(func() bool {
			address, held = w.full.addresses[label]
			return held
		})
	}
	return address
}

// Citing is each row whose text links to the issue named by label and that the second reader may
// read, as an answer Normalize normalized names it.
func (w *ReferencesAccessWorld) Citing(issue string) []string { return w.citing[issue] }

// Key is the key the seed gave the issue it names issue.
func (w *ReferencesAccessWorld) Key(issue string) string { return w.keys[issue] }

type referencesAccessNode struct {
	label    string
	readable bool
}

// Reads are the reads c-access sends a database of this world's seed, each addressed to the node
// its label names as this database holds it, or, for a node only the full seed holds, at the
// address the full seed's database holds it at, which names no row here. The second reader and the
// agent send every form of each. The first sends one form for each node and issue, which shows that
// the seed holds it and that a comparison can fail. The third sends every backlinks read, each
// question map, each block-links read, the whole reads of one readable and one hidden node, the
// reads within an issue, and one list by pages. The links into an issue on /api/v2 answer as the
// third reads the issue; the route refuses each of the others that is no backlinks read before it
// looks for a node.
func (w *ReferencesAccessWorld) Reads() []ReferencesAccessRead {
	var reads []ReferencesAccessRead
	trees := []http.Header{nil, {referencesAccessTreeHeader: {"1"}}}
	readers := []string{ReferencesAccessFirstReader, ReferencesAccessSecondReader, ReferencesAccessAgentReader, ReferencesAccessThirdReader}
	nodes := []referencesAccessNode{{"X", true}, {"Y", true}, {"R", true}, {"retired document", true}, {"requirement of X", true}, {"X's spec", true},
		{"followed ask", true}, {"pointers block", true}, {"comment that links the hidden nodes", true}, {"comment that links the hidden nodes block", true},
		{"comment that links the reserved items", true}, {"comment that links the reserved items block", true}, {"triggered lens", true}, {"lens on the result", true}, {"lens on the result's finding", true},
		{"P3", false}, {"comment of P", false}, {"comment of P block", false}, {"comment of P block, pinned past its revision", false},
		{"comment of P, a block it does not hold", false}, {"deleted comment of P block", false}, {"ask of P", false}, {"ask of P block", false},
		{"message of P", false}, {"second message of P", false}, {"second message of P block", false}, {"component of P", false},
		{"constraint of P", false}, {"result on the child of X", false}, {"result on X", false}, {"direct message", false},
		{"conversation file", false}, {"reserved constraint", false}, {"reserved lens", false}, {"reserved lens's finding", false},
		{"lens of P", false}, {"lens of P's finding", false}, {"risk of P", false},
		{"notes of P", false}, {"notes of P block", false}, {"constraint that stands on nothing", true}, {"check of X", true},
		{"constraint of P with no project", false}, {"risk of P with no project", false}}
	backlinks := []string{"X", "Y", "R"}
	if w.seed == referencesAuthorHalfSeed {
		nodes = []referencesAccessNode{{"X", true}, {"requirement of X", true}, {"triggered lens", true}, {"comment that links the reserved items", true},
			{"reserved constraint", false}, {"reserved lens", false}, {"reserved lens's finding", false}}
		backlinks = []string{"X"}
		readers = readers[:2]
	}
	send := func(versions []string, read ReferencesAccessRead, first, third bool) {
		name, path := read.Name, read.Path
		for _, version := range versions {
			for _, header := range trees {
				for _, reader := range readers {
					if reader == ReferencesAccessFirstReader && (!first || version != versions[0] || header != nil) || reader == ReferencesAccessThirdReader && !third {
						continue
					}
					read.Name = fmt.Sprintf("GET /api/%s/%s as %s%s%s", version, name, reader, treesName(header), w.pairName())
					read.Method, read.Path, read.Login, read.Header = http.MethodGet, "/api/"+version+"/"+path, reader, header
					reads = append(reads, read)
				}
			}
		}
	}
	both := []string{"v1", "v2"}
	for _, node := range nodes {
		address, third := url.QueryEscape(w.readAddress(node.label)), node.label == "X" || node.label == "P3"
		for _, direction := range []string{"to", "from"} {
			read := ReferencesAccessRead{
				Name: "references " + direction + "=" + node.label, Of: "node " + node.label, Path: "references?" + direction + "=" + address,
				Readable: node.readable, FirstReaderStatus: firstReaderStatus(node.label), ThirdReaderStatus: http.StatusForbidden,
			}
			send([]string{"v1"}, read, direction == "to", third)
			if direction == "to" && third {
				read.ThirdReaderStatus = http.StatusNotFound
				if node.readable {
					read.ThirdReaderStatus = http.StatusOK
				}
			}
			read.Path += "&limit=200"
			send([]string{"v2"}, read, false, third)
		}
		send(both, ReferencesAccessRead{
			Name: "reference-targets ref=" + node.label, Of: "target " + node.label, Path: "reference-targets?ref=" + address,
			Readable: node.readable, FirstReaderStatus: http.StatusOK, FirstReaderTagged: true, ThirdReaderStatus: http.StatusForbidden,
		}, true, third)
	}
	if w.seed == referencesAccessSeed {
		for _, surface := range []string{"header", "details"} {
			query := ReferenceRowsQuery(w.address("X"), surface).Encode()
			for _, read := range []struct{ route, page string }{{"reference-rows", "&limit=200"}, {"reference-row-count", ""}} {
				of := read.route + " of X on the " + surface
				send([]string{"v2"}, ReferencesAccessRead{
					Name: of, Of: of, Path: read.route + "?" + query + read.page, Readable: true, FirstReaderStatus: http.StatusOK, FirstReaderTagged: true,
				}, true, false)
			}
		}
		for _, source := range []struct {
			kind, label string
			readable    bool
		}{{"artifact", "X's spec", true}, {"comment", "comment that links the hidden nodes", true}, {"ask", "followed ask", true}, {"message", "message on X", true},
			{"artifact", "notes of P", false}, {"comment", "comment of P", false}, {"ask", "ask of P", false}, {"message", "message of P", false},
			{"artifact", "conversation file", false}} {
			send([]string{"v1"}, ReferencesAccessRead{
				Name: "references/questions of " + source.label, Of: "questions of " + source.label,
				Path:     "references/questions?kind=" + source.kind + "&id=" + w.sourceID(source.label),
				Readable: source.readable, FirstReaderStatus: http.StatusOK, FirstReaderTagged: source.label != "conversation file", ThirdReaderStatus: http.StatusForbidden,
			}, true, true)
		}
		for _, pair := range []struct {
			from, to string
			readable bool
		}{{"crossing", "X's spec", true}, {"pointers", "notes of P", false}, {"notes of P", "pointers", false}} {
			send(both, ReferencesAccessRead{
				Name: "block-links from=" + pair.from + " to=" + pair.to, Of: "links of " + pair.from + " to " + pair.to,
				Path:     "block-links?" + url.Values{"from": {w.address(pair.from)}, "to": {w.address(pair.to)}}.Encode(),
				Readable: pair.readable, FirstReaderStatus: http.StatusOK, ThirdReaderStatus: http.StatusForbidden,
			}, true, true)
		}
		send([]string{"v2"}, ReferencesAccessRead{
			Name: "references to=X by pages of one", Of: "node X", Path: "references?limit=1&to=" + url.QueryEscape(w.readAddress("X")),
			Readable: true, Pages: true, ThirdReaderStatus: http.StatusOK,
		}, false, true)
	}
	for _, issue := range backlinks {
		send([]string{"v2"}, ReferencesAccessRead{
			Name: "references within " + issue, Of: "node " + issue,
			Path: "references?within=true&kind=prevented_by,part_of&to=" + url.QueryEscape(w.address(issue)), Readable: true, ThirdReaderStatus: http.StatusOK,
		}, false, true)
		key := w.keys[issue]
		type route struct {
			name, path string
			windows    bool
		}
		v1 := "/api/v1/issues/" + key + "/references"
		routes := []route{{name: "GET /api/v1/issues/{key}/references", path: v1}}
		if issue != "Y" {
			routes = append(routes, route{name: "GET /api/v1/issues/{key}/references counts=only", path: v1 + "?counts=only"},
				route{name: "GET /api/v1/issues/{key}/references direction=in by windows", path: v1 + "?direction=in", windows: true},
				route{name: "GET /api/v1/issues/{key}/references direction=out by windows", path: v1 + "?direction=out", windows: true})
		}
		for _, query := range []string{"", "?mentions=false"} {
			routes = append(routes, route{name: "GET /api/v2/issues/{key}/reference-summary" + query, path: "/api/v2/issues/" + key + "/reference-summary" + query})
		}
		for _, relation := range []string{"links", "linked_from", "members", "members,links,linked_from", "mentions_out", "mentions_in"} {
			routes = append(routes, route{
				name: "GET /api/v2/issues/{key}/references relation=" + relation, path: "/api/v2/issues/" + key + "/references?relation=" + relation,
			})
		}
		for _, route := range routes {
			for _, header := range trees {
				for _, reader := range readers {
					if reader == ReferencesAccessFirstReader && (route.path != v1 || header != nil) {
						continue
					}
					reads = append(reads, ReferencesAccessRead{
						Name:   fmt.Sprintf("%s of %s as %s%s%s", route.name, issue, reader, treesName(header), w.pairName()),
						Of:     "issue " + issue,
						Method: http.MethodGet, Path: route.path, Login: reader, Header: header, Backlinks: true, Readable: true, Windows: route.windows, FirstReaderStatus: http.StatusOK, FirstReaderTagged: true,
					})
				}
			}
		}
	}
	return reads
}

func firstReaderStatus(label string) int {
	switch label {
	case "comment of P block, pinned past its revision", "comment of P, a block it does not hold", "deleted comment of P block":
		return http.StatusNotFound
	}
	return http.StatusOK
}

func (w *ReferencesAccessWorld) pairName() string {
	if w.seed == referencesAuthorHalfSeed {
		return ", on the pair with no private project"
	}
	return ""
}

func treesName(header http.Header) string {
	if header == nil {
		return ""
	}
	return ", " + referencesAccessTreeHeader + ": 1"
}

func (w *ReferencesAccessWorld) readAddress(label string) string {
	switch label {
	case "comment of P block, pinned past its revision":
		return w.itemBlockAddress("comment of P") + "@v2"
	case "requirement of X":
		return refs.BlockRef(w.address("X")+"/spec", referencesAccessRequirement)
	case "check of X":
		return refs.BlockRef(w.address("verification of X"), referencesAccessCheckOfX)
	case "comment of P, a block it does not hold":
		return w.address("comment of P") + "#b-the-block-it-does-not-hold"
	case "comment of P block", "deleted comment of P block", "ask of P block", "second message of P block",
		"comment that links the hidden nodes block", "comment that links the reserved items block":
		return w.itemBlockAddress(strings.TrimSuffix(label, " block"))
	}
	return w.address(label)
}

func (w *ReferencesAccessWorld) sourceID(label string) string {
	for _, held := range []*ReferencesAccessWorld{w, w.full} {
		if id, ok := held.documents[label]; ok {
			return id
		}
	}
	address := w.address(label)
	return address[strings.LastIndex(address, "/")+1:]
}

func (w *ReferencesAccessWorld) itemBlockAddress(item string) string {
	held := w
	if _, ok := w.addresses[item]; !ok {
		held = w.full
	}
	if blocks := held.blocks[item]; len(blocks) > 0 {
		return refs.BlockRef(held.addresses[item], blocks[0])
	}
	return held.addresses[item] + "#b-" + strings.ReplaceAll(item, " ", "-")
}

var (
	referencesAccessUUID     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	referencesAccessIssueKey = regexp.MustCompile(`\b(?:` + ReferencesAccessPublicProject + `|` + referencesAccessPrivate + `)-[1-9][0-9]*\b`)
	referencesAccessTime     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	referencesAccessListed   = []string{"links", "linked_from", "members"}
)

// Normalize answers status and body as a comparison of c-access reads them: each id and issue key
// a server assigned replaced by the label of the seed row that holds it, from the full seed's
// labels and this world's own. Times and source_seq values use only the exact stored local
// inventory frozen by PrepareReferencesAccessScalars; a value no label names is marked
// UNLABELLED. Each list the backlinks read orders by an id a server assigned is sorted again by
// label: links, linked_from, the items of a page of its rows and the links of each of those within each run of one node kind,
// and members across kinds, since the read orders them by an id or an address. Every other order
// stays as answered.
func (w *ReferencesAccessWorld) Normalize(status int, body []byte) []byte {
	labels := maps.Clone(w.full.values)
	maps.Copy(labels, w.values)
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return []byte(strconv.Itoa(status) + " " + w.normalizeText(string(body), labels))
	}
	normalized := w.normalizeValue("", decoded, labels)
	if object, ok := normalized.(map[string]any); ok {
		lists := referencesAccessListed
		if _, whole := object["node"]; !whole {
			lists = append(slices.Clone(lists), "items")
		}
		for _, name := range lists {
			rows, _ := object[name].([]any)
			sortListed(rows, name == "members")
		}
		items, _ := object["items"].([]any)
		for _, item := range items {
			if thing, ok := item.(map[string]any); ok {
				links, _ := thing["links"].([]any)
				sortListed(links, false)
			}
		}
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return []byte(strconv.Itoa(status) + " " + err.Error())
	}
	return []byte(strconv.Itoa(status) + " " + string(encoded))
}

func sortListed(rows []any, acrossKinds bool) {
	for len(rows) > 0 {
		run := 1
		for run < len(rows) && (acrossKinds || listedKind(rows[run]) == listedKind(rows[0])) {
			run++
		}
		slices.SortStableFunc(rows[:run], func(a, b any) int { return strings.Compare(listedKey(a), listedKey(b)) })
		rows = rows[run:]
	}
}

func listedKind(row any) string {
	kind, _, _ := strings.Cut(listedKey(row), "\x00")
	return kind
}

func listedKey(row any) string {
	object, ok := row.(map[string]any)
	if !ok {
		return ""
	}
	if link, ok := object["row"].(map[string]any); ok {
		object = link
	}
	if node, ok := object["node"].(map[string]any); ok {
		object = node
	}
	kind, _ := object["kind"].(string)
	for _, name := range []string{"id", "address"} {
		if id, ok := object[name].(string); ok && id != "" {
			return kind + "\x00" + id
		}
	}
	if artifact, ok := object["artifact"].(map[string]any); ok {
		id, _ := artifact["id"].(string)
		return kind + "\x00" + id
	}
	return kind
}

func (w *ReferencesAccessWorld) normalizeValue(key string, value any, labels map[string]string) any {
	switch value := value.(type) {
	case map[string]any:
		normalized := make(map[string]any, len(value))
		for name, member := range value {
			normalized[name] = w.normalizeValue(name, member, labels)
		}
		return normalized
	case []any:
		normalized := make([]any, len(value))
		for index, member := range value {
			normalized[index] = w.normalizeValue(key, member, labels)
		}
		return normalized
	case string:
		return w.normalizeText(value, labels)
	case json.Number:
		if key == "source_seq" {
			return w.eventLabel(value)
		}
		return value
	}
	return value
}

func (w *ReferencesAccessWorld) normalizeText(value string, labels map[string]string) string {
	value = referencesAccessTime.ReplaceAllStringFunc(value, w.timeLabel)
	value = referencesAccessUUID.ReplaceAllStringFunc(value, func(id string) string {
		if label, ok := labels[id]; ok {
			return label
		}
		return "{UNLABELLED id " + id + "}"
	})
	return referencesAccessIssueKey.ReplaceAllStringFunc(value, func(key string) string {
		if label, ok := labels[key]; ok {
			return label
		}
		return "{UNLABELLED key " + key + "}"
	})
}

func (w *ReferencesAccessWorld) timeLabel(written string) string {
	at, err := time.Parse(time.RFC3339Nano, written)
	if err == nil {
		if label, ok := w.scalarTimes[at.UTC()]; ok {
			return label
		}
	}
	return "{UNLABELLED time " + written + "}"
}

func (w *ReferencesAccessWorld) eventLabel(number json.Number) any {
	value, err := number.Int64()
	if err == nil {
		if label, ok := w.scalarSequences[value]; ok {
			return label
		}
	}
	return "{UNLABELLED source_seq " + number.String() + "}"
}
