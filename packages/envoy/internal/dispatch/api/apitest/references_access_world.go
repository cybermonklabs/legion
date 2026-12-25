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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Client sends one request to a Dispatch server and answers its status and body: as login, where
// login is not empty, with each field of header beside the request's own. A body of []byte is
// sent as it is, under the Content-Type header names; any other body that is not nil is sent as
// JSON.
type Client interface {
	Do(t testing.TB, method, path string, body any, login string, header http.Header) (status int, response []byte)
}

// ReferencesAccessDatabase is the database a server of a references access world serves, which
// the world writes where the API writes nothing: a *pgxpool.Pool holds it.
type ReferencesAccessDatabase interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// The readers of a references access world, as c-access names them: the first may read the
// private project, is the author of the reserved block and lens and is a party of the
// conversations; the second is a full member who may read the public project alone; the third is
// a restricted member the public project's list names.
const (
	ReferencesAccessFirstReader  = "alice"
	ReferencesAccessSecondReader = "bob"
	ReferencesAccessThirdReader  = "carol@example.com"
)

// ReferencesAccessRead is one read a references access world sends: its name, which says the read,
// its route, the node it reads and its reader, and pairs it with the read of the same name a world
// of the other database sends; the request; whether it is the backlinks read of an issue; whether
// the second reader may read the node it reads; and the status the first reader's read of it
// answers on the full seed, where she may read every row, so that a read that addresses no node
// fails at once rather than answering every reader alike.
type ReferencesAccessRead struct {
	Name              string
	Method            string
	Path              string
	Login             string
	Header            http.Header
	Backlinks         bool
	Readable          bool
	FirstReaderStatus int
}

// ReferencesAccessWorld is what one seed of c-access wrote into one database: the address each
// labelled node has there, the label of each value its server assigned, and where each labelled
// write began in the database's clock and its event log.
type ReferencesAccessWorld struct {
	seed      string
	full      *ReferencesAccessWorld
	addresses map[string]string
	keys      map[string]string
	documents map[string]string
	blocks    map[string][]string
	values    map[string]string
	marks     []referencesAccessMark
	end       referencesAccessMark
	finding   referencesAccessFinding
	windows   int
}

type referencesAccessMark struct {
	label string
	at    time.Time
	event int64
}

type referencesAccessFinding struct {
	node    graphstore.Node
	tuples  []graphstore.Tuple
	address string
}

const (
	referencesAccessSeed       = "c-access"
	referencesAuthorHalfSeed   = "c-access, no private project"
	referencesAccessPrivate    = "PRIV"
	referencesAccessPublic     = "PUB"
	referencesAccessSession    = "refs-access-session"
	referencesAccessRole       = "legion-priv-reviewer"
	referencesAccessCommit     = "1111111111111111111111111111111111111111"
	referencesAccessFootnoted  = 16
	referencesAccessCheck      = `run="go test ./..." negative_control="Break the read and watch it fail."`
	referencesAccessTreeHeader = "Dispatch-Trees"
)

// SeedReferencesAccess writes c-access's seed into the database client's server serves: P, a
// private project, and PUB, a public one, and every row its run names, each in a labelled write
// of its own, through the API where the API writes the row and into database where it does not.
func SeedReferencesAccess(t testing.TB, client Client, database ReferencesAccessDatabase) *ReferencesAccessWorld {
	t.Helper()
	s := newReferencesAccessSeeder(t, client, database, referencesAccessSeed, nil)
	s.seedAccess()
	return s.finish()
}

// SeedReferencesAccessWithout writes c-access's seed without the rows the second reader may not
// read: the same writes in the same order less each write of such a row, P a private project with
// no rows, a readable text word for word, a parent in P left unset, the reserved block and lens
// left out, the finding's tie to that lens left out, and the retired document kept retired. full
// is the full seed's world, which a read of a node this database does not hold takes its address
// from.
func SeedReferencesAccessWithout(t testing.TB, client Client, database ReferencesAccessDatabase, full *ReferencesAccessWorld) *ReferencesAccessWorld {
	t.Helper()
	s := newReferencesAccessSeeder(t, client, database, referencesAccessSeed, full)
	s.seedAccess()
	return s.finish()
}

// SeedReferencesAuthorHalf writes the pair of c-access with no private project: PUB, an issue of
// it, a lens on that issue reserved for the first reader, and a finding of that lens nobody
// reserved.
func SeedReferencesAuthorHalf(t testing.TB, client Client, database ReferencesAccessDatabase) *ReferencesAccessWorld {
	t.Helper()
	s := newReferencesAccessSeeder(t, client, database, referencesAuthorHalfSeed, nil)
	s.seedAuthorHalf()
	return s.finish()
}

// SeedReferencesAuthorHalfWithout writes the same pair with the finding alone: the reserved lens and
// the finding's tie to it left out.
func SeedReferencesAuthorHalfWithout(t testing.TB, client Client, database ReferencesAccessDatabase, full *ReferencesAccessWorld) *ReferencesAccessWorld {
	t.Helper()
	s := newReferencesAccessSeeder(t, client, database, referencesAuthorHalfSeed, full)
	s.seedAuthorHalf()
	return s.finish()
}

type referencesAccessSeeder struct {
	t        testing.TB
	client   Client
	database ReferencesAccessDatabase
	world    *ReferencesAccessWorld
	without  bool
}

func newReferencesAccessSeeder(t testing.TB, client Client, database ReferencesAccessDatabase, seed string, full *ReferencesAccessWorld) *referencesAccessSeeder {
	t.Helper()
	world := &ReferencesAccessWorld{
		seed: seed, addresses: map[string]string{}, keys: map[string]string{}, documents: map[string]string{}, values: map[string]string{},
		blocks: map[string][]string{},
	}
	world.full = world
	if full != nil {
		if full.full != full {
			full = full.full
		}
		if full.seed != seed {
			t.Fatalf("the world without the second reader's rows is a seed of %q, and the full world it is read against a seed of %q", seed, full.seed)
		}
		world.full = full
	}
	return &referencesAccessSeeder{t: t, client: client, database: database, world: world, without: full != nil}
}

func (s *referencesAccessSeeder) seedAccess() {
	s.t.Helper()
	s.project("project PUB", referencesAccessPublic)
	s.project("project P", referencesAccessPrivate)
	s.write("P made private", false, func() {
		s.exec("make P private", `update projects set owner = $1, visibility = 'private' where key = $2`, ReferencesAccessFirstReader, referencesAccessPrivate)
		s.exec("name the first reader on P's list", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $2::text))`, referencesAccessPrivate, ReferencesAccessFirstReader)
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
	s.issue("P5", true, referencesAccessPrivate, "The issue of P the third document moves into", "", "")
	s.issue("P6", true, referencesAccessPrivate, "The issue of P its lens stands under", "", "")
	s.issue("R", false, referencesAccessPublic, "The issue of PUB that holds the retired document", "", "")
	s.issue("L1", false, referencesAccessPublic, "The issue the first moved document leaves", "", "")
	s.issue("L2", false, referencesAccessPublic, "The issue the second moved document leaves", "", "")
	s.issue("L3", false, referencesAccessPublic, "The issue the third moved document leaves", "", "")
	s.issue("D", false, referencesAccessPublic, "The issue the moved documents of PUB move to", "", "")
	s.issue("S", false, referencesAccessPublic, "The issue whose document links to a block of P", "", "")
	s.issue("G", false, referencesAccessPublic, "The issue the reserved lens stands under", "", "")
	s.issue("F", false, referencesAccessPublic, "The issue of the footnoted documents", "", "")
	s.issue("Z", false, referencesAccessPublic, "The issue of PUB that only the third moved document's block cites", "", "")
	s.comment("first reader's comment", false, "R", "The first reader writes on PUB before she writes anywhere else.", "")

	s.document("member of P", true, "P4", "member.md", "# Member\n\nA document of P that X's spec links to.\n")
	s.document("retired document", false, "R", "retired.md", "# Retired\n\nA document of PUB that X's spec links to.\n")
	s.document("verification of P1", true, "P1", "verification.md", ":::check{#pcheck "+referencesAccessCheck+"}\nThe parent of X answers.\n:::\n")
	s.issue("X", false, referencesAccessPublic, "The issue read", "P1",
		"# X\n\nIt names "+s.address("P3")+", "+s.address("member of P")+" and "+s.address("retired document")+".\n")
	s.document("verification of X", false, "X", "verification.md", ":::check{#xcheck "+referencesAccessCheck+"}\nThe issue read answers.\n:::\n")
	s.issue("Y", false, referencesAccessPublic, "The issue of PUB that mentions X", "P2", "# Y\n\nIt mentions "+s.address("X")+".\n")
	s.issue("child of X", true, referencesAccessPrivate, "The issue of P whose parent is X", "X", "")
	s.issue("P mentions X", true, referencesAccessPrivate, "The issue of P that mentions X", "", "# Mention\n\nIt mentions "+s.address("X")+".\n")
	s.document("notes of P", true, "P4", "notes.md", "# Notes\n\nThese cite "+s.address("X")+".\n")
	s.comment("comment of P", true, "P4", "This comment cites "+s.address("X")+".", "")
	s.comment("deleted comment of P", true, "P4", "This comment cites "+s.address("X")+" until it is deleted.", "")
	s.write("deleted comment of P deleted", true, func() {
		s.send("delete the second comment of P", http.MethodDelete, "/api/v1/comments/"+s.id("deleted comment of P"), nil, http.StatusOK)
	})
	s.write("ask of P", true, func() {
		created := s.send("open the ask on the notes of P", http.MethodPost, "/api/v1/issues/"+s.world.keys["P4"]+"/asks", map[string]any{
			"question": "Does " + s.address("X") + " ship first?",
			"anchor":   map[string]any{"artifact": s.world.documents["notes of P"], "quote": "These cite"},
		}, http.StatusCreated)
		s.holdItem("ask of P", "ask", "P4", stringField(s.t, created, "id"))
	})
	s.message("message of P", "This message cites "+s.address("X")+".")
	s.message("second message of P", "This message cites "+s.address("X")+" from its block.")
	s.write("component of P", true, func() {
		s.exec("store P's architecture source", `
			insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'example/architecture', 'main', 1, '{"kind":"system","id":"references-access"}')`, referencesAccessPrivate)
		s.exec("store P's architecture snapshot", `insert into architecture_snapshots (id, project_key, commit, files) values (1, $1, 'c1', '{}')`, referencesAccessPrivate)
		s.exec("store P's component", `
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ($1, 'vault', 'The vault', $2, null, 1, 1)`, referencesAccessPrivate, "The vault serves "+s.address("X")+".")
		s.link("the component's link to X", "component", referencesAccessPrivate+"/vault", "X")
		s.hold("component of P", "dispatch://"+referencesAccessPrivate+"/component/vault")
	})
	s.write("constraint of P", true, func() {
		created := s.send("write the constraint of P", http.MethodPost, "/api/v1/issues/"+s.world.keys["P4"]+"/constraints", map[string]any{
			"standard": "The vault standard", "reference": "The standard " + s.address("X") + " keeps",
		}, http.StatusCreated)
		s.holdStored("constraint of P", graphstore.KindConstraint, stringField(s.t, created, "id"))
	})
	s.write("constraint of P links X", true, func() {
		s.link("the constraint's link to X", graphstore.KindConstraint, s.id("constraint of P"), "X")
	})
	s.result("result on the child of X", "child of X", "xcheck")
	s.result("result on X", "X", "pcheck")
	s.write("session links X", true, func() {
		s.seedNodes("the session's node", graphstore.SessionNode(referencesAccessSession, s.firstReader(), s.at(), graphstore.NoEvent))
		s.link("the session's link to X", graphstore.KindSession, referencesAccessSession, "X")
	})
	s.write("role of P links X", true, func() {
		s.seedNodes("the role's node", graphstore.RoleNode(referencesAccessRole, s.firstReader(), s.at(), graphstore.NoEvent))
		s.link("the role's link to X", graphstore.KindRole, referencesAccessRole, "X")
	})
	s.write("role's page links X", true, func() {
		page := graphstore.RolePageID(referencesAccessRole)
		s.seedNodes("the role's page", graphstore.PageNode(page, s.firstReader(), s.at(), graphstore.NoEvent))
		s.seedTuples("the page's place under its role", graphstore.Tuple{
			FromKind: graphstore.KindPage, FromID: page, Kind: graphstore.TuplePartOf, ToKind: graphstore.KindRole, ToID: referencesAccessRole,
			At: s.at(), Who: s.firstReader(), SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		s.link("the page's link to X", graphstore.KindPage, page, "X")
	})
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
	s.write("conversation's comment", true, func() {
		var refKey string
		if err := s.database.QueryRow(s.t.Context(), `select ref_key from artifacts where id = $1::uuid`, s.world.documents["conversation file"]).Scan(&refKey); err != nil {
			s.t.Fatalf("read the conversation file's address: %v", err)
		}
		id, err := WriteConversationFileComment(s.t.Context(), s.database, s.world.documents["conversation file"], refKey, referencesAccessSession,
			"This comment cites "+s.address("X")+".")
		if err != nil {
			s.t.Fatalf("write the comment on the conversation's file: %v", err)
		}
		s.value(id, "conversation's comment")
		s.hold("conversation's comment", "dispatch://"+s.world.keys["X"]+"/comment/"+id)
	})

	s.document("first moved document", false, "L1", "moved-one.md", "# Moved one\n\nIt cites "+s.address("L1")+".\n")
	s.document("block of P beside the first", true, "P4", "beside-one.md", "# Beside one\n\nIt cites "+s.address("L1")+".\n")
	s.document("second moved document", false, "L2", "moved-two.md", "# Moved two\n\nIt cites "+s.address("L2")+".\n")
	if s.without {
		s.document("reserved document", false, "L2", "beside-two.md", "# Beside two\n")
	} else {
		s.document("reserved document", false, "L2", "beside-two.md", "# Beside two\n\nIt cites "+s.address("L2")+".\n")
	}
	s.write("reserved block", true, func() {
		block := s.citingBlock("reserved document")
		s.reserve("the block of PUB beside the second", refs.BlockNodeKind, block)
	})
	s.document("third moved document", true, "L3", "moved-three.md", "# Moved three\n\nIt cites "+s.address("Z")+".\n")
	s.comment("anchored comment", false, "L3", "This comment on the third document cites "+s.address("X")+".", "third moved document")
	s.move("first moved document moved", false, "first moved document", "D")
	s.move("second moved document moved", false, "second moved document", "D")
	s.move("third moved document moved into P", true, "third moved document", "P5")
	s.document("pointers", false, "S", "pointers.md", "# Pointers\n\nIt cites "+s.blockAddress("block of P beside the first")+
		" and "+s.blockAddress("first moved document")+".\n")
	s.blockAddress("pointers")

	s.write("lens of PUB", true, func() { s.lens("G", "lens of PUB") })
	s.finding("finding of PUB", "G", "lens of PUB", "The finding of PUB.")
	s.write("lens of PUB reserved", true, func() { s.reserve("the lens of PUB", graphstore.KindLens, s.id("lens of PUB")) })

	s.write("retired document retired", false, func() {
		tx := s.begin("retire the document of PUB")
		defer tx.Rollback(s.t.Context())
		if _, err := docs.RetireDocument(s.t.Context(), tx, s.world.documents["retired document"], s.firstReader(), "Replaced by a pre-mortem lens of P."); err != nil {
			s.t.Fatalf("retire the document of PUB: %v", err)
		}
		s.commit(tx, "retire the document of PUB")
	})
	s.write("lens of P", true, func() { s.lens("P6", "lens of P") })
	s.write("retired document moved to the lens of P", true, func() {
		var refKey string
		if err := s.database.QueryRow(s.t.Context(), `select ref_key from artifacts where id = $1::uuid`, s.world.documents["retired document"]).Scan(&refKey); err != nil {
			s.t.Fatalf("read the retired document's address: %v", err)
		}
		s.seedTuples("the retired document's move to the lens of P", graphstore.Tuple{
			FromKind: graphstore.KindArtifact, FromID: refKey, Kind: graphstore.TupleMovedTo, ToKind: graphstore.KindLens, ToID: s.id("lens of P"),
			At: s.at(), Who: s.firstReader(), SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	})
	s.finding("finding of P", "P6", "lens of P", "The finding of P.")
	s.write("risk of P", true, func() {
		created := s.send("write the risk of P", http.MethodPost, "/api/v1/issues/"+s.world.keys["P6"]+"/risks", map[string]any{
			"lens": s.address("lens of P"), "heading": "The vault opens", "early_warning": "The vault hums", "prevention": "Lock the vault",
		}, http.StatusCreated)
		s.holdStored("risk of P", graphstore.KindRisk, stringField(s.t, created, "id"))
	})

	for number := 1; number <= referencesAccessFootnoted; number++ {
		name := "footnoted " + strconv.Itoa(number)
		s.document(name, false, "F", "footnoted-"+strconv.Itoa(number)+".md", footnoted(s.address("X"), name))
	}
	s.document("footnoted of P", true, "P4", "footnoted.md", footnoted(s.address("X"), "footnoted of P"))
}

func (s *referencesAccessSeeder) seedAuthorHalf() {
	s.t.Helper()
	s.project("project PUB", referencesAccessPublic)
	s.readers(false)
	s.issue("G", false, referencesAccessPublic, "The issue the reserved lens stands under", "", "")
	s.write("lens of PUB", true, func() { s.lens("G", "lens of PUB") })
	s.finding("finding of PUB", "G", "lens of PUB", "The finding of PUB.")
	s.write("lens of PUB reserved", true, func() { s.reserve("the lens of PUB", graphstore.KindLens, s.id("lens of PUB")) })
}

func footnoted(issue, name string) string {
	return "# " + name + "\n\nIt cites " + issue + ".[^note]\n\n[^note]: The note of " + name + ".\n"
}

// finish marks the end of the seed, labels its blocks and gathers the database's statistics, so
// that its reads plan over the seed's rows, as a production database's reads plan over its own,
// rather than over the empty tables of the template the database was cloned from, which also
// keeps the reads of c-access's Part 1 inside its case's time cap.
func (s *referencesAccessSeeder) finish() *ReferencesAccessWorld {
	s.t.Helper()
	world := s.world
	world.end = s.markAt("the end of the seed")
	s.labelBlocks()
	s.exec("gather the seed's statistics", `analyze`)
	if world.full == world && world.seed == referencesAccessSeed {
		status, body := s.client.Do(s.t, http.MethodGet, "/api/v2/references?limit=1&to="+url.QueryEscape(world.addresses["X"]), nil, ReferencesAccessFirstReader, nil)
		var page struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal(body, &page); status != http.StatusOK || err != nil {
			s.t.Fatalf("count the first reader's edges into X: %d %s (%v)", status, body, err)
		}
		world.windows = page.Total
	}
	return world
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
	if err := s.database.QueryRow(s.t.Context(), `select clock_timestamp(), coalesce((select max(id) from events), 0)`).Scan(&mark.at, &mark.event); err != nil {
		s.t.Fatalf("read where %s begins: %v", label, err)
	}
	return mark
}

func (s *referencesAccessSeeder) at() time.Time {
	return s.world.marks[len(s.world.marks)-1].at
}

func (s *referencesAccessSeeder) firstReader() model.Actor {
	return model.Actor{Kind: "user", ID: ReferencesAccessFirstReader}
}

func (s *referencesAccessSeeder) readers(third bool) {
	s.t.Helper()
	s.write("readers", false, func() {
		s.exec("record the first and second readers", `
			insert into people (email, member_kind) values ($1, 'full'), ($2, 'full') on conflict (email) do nothing`,
			ReferencesAccessFirstReader, ReferencesAccessSecondReader)
		if !third {
			return
		}
		s.exec("record the third reader", `
			insert into people (email, member_kind) values ($1, 'restricted')
			on conflict (email) do update set member_kind = excluded.member_kind`, ReferencesAccessThirdReader)
		s.exec("name the third reader on PUB's list", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))`,
			referencesAccessPublic, ReferencesAccessThirdReader, ReferencesAccessFirstReader)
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
	status, response := s.client.Do(s.t, method, path, body, ReferencesAccessFirstReader, header)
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
	s.world.addresses[label] = address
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

func (s *referencesAccessSeeder) issue(label string, hidden bool, project, title, parent, spec string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		body := map[string]any{"project": project, "title": title, "force": true}
		if key, held := s.world.keys[parent]; held {
			body["parent"] = key
		}
		if spec != "" {
			body["spec"] = spec
		}
		created := s.send("create "+label, http.MethodPost, "/api/v1/issues", body, http.StatusCreated)
		key := stringField(s.t, created, "key")
		s.world.keys[label] = key
		s.value(key, label)
		s.hold(label, "dispatch://"+key)
		if spec, _ := created["primary_artifact_id"].(string); spec != "" {
			s.value(spec, label+"'s spec")
			s.world.documents[label+"'s spec"] = spec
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
	})
}

func (s *referencesAccessSeeder) holdItem(label, kind, issue, id string) {
	s.value(id, label)
	s.hold(label, "dispatch://"+s.world.keys[issue]+"/"+kind+"/"+id)
}

func (s *referencesAccessSeeder) holdStored(label, kind, id string) {
	s.value(id, label)
	s.hold(label, refs.StoreRef(kind, id))
}

func (s *referencesAccessSeeder) comment(label string, hidden bool, issue, body, anchor string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		input := map[string]any{"body": body}
		if document, held := s.world.documents[anchor]; held {
			input["anchor"] = map[string]any{"artifact": document, "quote": "It cites"}
		}
		created := s.send("write "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/comments", input, http.StatusCreated)
		s.holdItem(label, "comment", issue, stringField(s.t, created, "id"))
	})
}

func (s *referencesAccessSeeder) message(label, body string) {
	s.t.Helper()
	s.write(label, true, func() {
		created := s.send("write "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys["P4"]+"/messages", map[string]any{"body": body}, http.StatusCreated)
		s.holdItem(label, "message", "P4", stringField(s.t, created, "id"))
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

func (s *referencesAccessSeeder) lens(issue, label string) string {
	s.t.Helper()
	key := s.world.keys[issue]
	invoked := s.send("invoke "+label, http.MethodPost, "/api/v1/issues/"+key+"/lenses", map[string]any{
		"on": "dispatch://" + key, "kind": graphstore.LensKindPreMortem,
	}, http.StatusCreated)
	id := stringField(s.t, invoked, "id")
	s.holdStored(label, graphstore.KindLens, id)
	return id
}

func (s *referencesAccessSeeder) finding(label, issue, lens, words string) {
	s.t.Helper()
	if !s.without || label != "finding of PUB" {
		s.write(label, lens == "lens of P", func() {
			lensID := s.id(lens)
			added := s.send("add "+label, http.MethodPost, "/api/v1/issues/"+s.world.keys[issue]+"/nodes/"+
				url.PathEscape(graphstore.KindLens+"/"+lensID)+"/findings", map[string]any{"text": words}, http.StatusCreated)
			blockID := stringField(s.t, added, "block_id")
			s.value(blockID, label)
			s.hold(label, refs.BlockRef(refs.StoreRef(graphstore.KindLens, lensID), blockID))
			if label == "finding of PUB" {
				s.world.finding = s.readFinding(graphstore.FindingID(lensID, blockID), s.address(label))
			}
		})
		return
	}
	s.write(label, false, func() {
		held := s.world.full.finding
		node := held.node
		node.MadeAt, node.SourceEvent = s.at(), graphstore.NoEvent
		tuples := make([]graphstore.Tuple, 0, len(held.tuples))
		for _, tuple := range held.tuples {
			if tuple.Kind == graphstore.TuplePartOf && tuple.ToKind == graphstore.KindLens {
				continue
			}
			tuple.At, tuple.SourceEvent = s.at(), graphstore.NoEvent
			tuples = append(tuples, tuple)
		}
		s.seedNodes("the finding of PUB with no lens", node)
		s.seedTuples("the facts of the finding of PUB with no lens", tuples...)
		s.hold(label, held.address)
	})
}

func (s *referencesAccessSeeder) readFinding(id, address string) referencesAccessFinding {
	s.t.Helper()
	ctx := s.t.Context()
	tx := s.begin("read the finding of PUB")
	defer tx.Rollback(ctx)
	node, found, err := graphstore.ReadAnyNode(ctx, tx, refs.BlockNodeKind, id)
	if err != nil || !found {
		s.t.Fatalf("read the finding %s: found=%t err=%v", id, found, err)
	}
	rows, err := tx.Query(ctx, `
		select kind, to_kind, to_id, who, asserted from graph_tuples
		where from_kind = $1 and from_id = $2
		order by seq`, refs.BlockNodeKind, id)
	if err != nil {
		s.t.Fatalf("read the facts of the finding %s: %v", id, err)
	}
	defer rows.Close()
	held := referencesAccessFinding{node: node, address: address}
	for rows.Next() {
		tuple := graphstore.Tuple{FromKind: refs.BlockNodeKind, FromID: id}
		var who []byte
		if err := rows.Scan(&tuple.Kind, &tuple.ToKind, &tuple.ToID, &who, &tuple.Asserted); err != nil {
			s.t.Fatalf("read a fact of the finding %s: %v", id, err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			s.t.Fatalf("decode the writer of a fact of the finding %s: %v", id, err)
		}
		if graphstore.IsBaseAttribute(tuple.Kind) {
			continue
		}
		held.tuples = append(held.tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the facts of the finding %s: %v", id, err)
	}
	return held
}

func (s *referencesAccessSeeder) reserve(what, kind, id string) {
	s.t.Helper()
	ctx := s.t.Context()
	tx := s.begin("reserve " + what)
	defer tx.Rollback(ctx)
	node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
	if err != nil || !found {
		s.t.Fatalf("read %s %s to reserve it: found=%t err=%v", kind, id, found, err)
	}
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
		s.t.Fatalf("reserve %s for its author: %v", what, err)
	}
	s.commit(tx, "reserve "+what)
}

func (s *referencesAccessSeeder) seedNodes(what string, nodes ...graphstore.Node) {
	s.t.Helper()
	tx := s.begin(what)
	defer tx.Rollback(s.t.Context())
	if err := graphseedtest.SeedNodes(s.t.Context(), tx, nodes...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
	s.commit(tx, what)
}

func (s *referencesAccessSeeder) seedTuples(what string, tuples ...graphstore.Tuple) {
	s.t.Helper()
	tx := s.begin(what)
	defer tx.Rollback(s.t.Context())
	if err := graphseedtest.SeedTuples(s.t.Context(), tx, tuples...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
	s.commit(tx, what)
}

func (s *referencesAccessSeeder) link(what, kind, id, target string) {
	s.t.Helper()
	s.exec(what, `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'issue', $3) on conflict do nothing`, kind, id, s.world.keys[target])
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
		return s.world.full.addresses[document+" block"]
	}
	node := s.citingBlock(document)
	address := refs.BlockRef(s.address(document), node[strings.LastIndex(node, "#")+1:])
	s.hold(document+" block", address)
	return address
}

func (s *referencesAccessSeeder) move(label string, hidden bool, document, issue string) {
	s.t.Helper()
	s.write(label, hidden, func() {
		if label == "first moved document moved" {
			s.blockAddress(document)
		}
		if label == "third moved document moved into P" {
			s.blockAddress(document)
		}
		tx := s.begin(label)
		defer tx.Rollback(s.t.Context())
		s.moveDocument(tx, s.world.documents[document], s.world.keys[issue])
		s.commit(tx, label)
	})
}

func (s *referencesAccessSeeder) moveDocument(tx pgx.Tx, document, issue string) {
	s.t.Helper()
	ctx := s.t.Context()
	if _, err := tx.Exec(ctx, `
		update artifacts set issue_key = $2, project_key = (select project_key from issues where key = $2)
		where id = $1::uuid`, document, issue); err != nil {
		s.t.Fatalf("move the document %s to %s: %v", document, issue, err)
	}
	if _, err := tx.Exec(ctx, `
		update search_items set issue_key = $2, project_key = (select project_key from issues where key = $2)
		where kind = 'document' and id = $1`, document, issue); err != nil {
		s.t.Fatalf("relabel the search item of the document %s moved to %s: %v", document, issue, err)
	}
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

// WriteConversationFileComment writes a comment of session on the conversation file fileID, at
// the address fileRefKey, as the seed command's comment writer writes one, which no API route
// writes: the comment's node and who wrote it through the store's writer, then its row, its blocks
// and their links, its windows and its own mentions, in one transaction. It answers the comment's
// id.
func WriteConversationFileComment(ctx context.Context, database ReferencesAccessDatabase, fileID, fileRefKey, session, body string) (string, error) {
	tx, err := database.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin the comment on %s: %w", fileRefKey, err)
	}
	defer tx.Rollback(ctx)
	var id string
	var at time.Time
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now()`).Scan(&id, &at); err != nil {
		return "", fmt.Errorf("draw the comment's id: %w", err)
	}
	author := model.Actor{Kind: "session", ID: session}
	project, parties := graphstore.SessionScope("", session)
	node, tuples := graphstore.CommentFacts(nil, id, author, at, graphstore.NoEvent, "", fileRefKey, project, parties)
	authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, id, author, at, graphstore.NoEvent)
	if !named {
		return "", fmt.Errorf("the session %s names nobody the store can name", session)
	}
	for index := range authors {
		authors[index].Restates = true
	}
	if err := graphstore.Write(ctx, tx, append([]graphstore.Node{node}, authors...), append(tuples, facts...)); err != nil {
		return "", fmt.Errorf("write the comment's node: %w", err)
	}
	recorded, err := json.Marshal(author)
	if err != nil {
		return "", fmt.Errorf("encode the comment's author: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into comments (id, artifact_id, author, body, created_at, node_kind, node_address)
		values ($1::uuid, $2::uuid, $3::jsonb, $4, $5, $6, $1)`, id, fileID, recorded, body, at, graphstore.KindComment); err != nil {
		return "", fmt.Errorf("write the comment's row: %w", err)
	}
	located := text.ExtractAt(body, text.Origins{})
	if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, text.Origins{}, at, located, nil); err != nil {
		return "", fmt.Errorf("index the comment's blocks: %w", err)
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, id); err != nil {
		return "", fmt.Errorf("write the comment's windows: %w", err)
	}
	for _, ref := range text.Refs(located) {
		target, ok := refs.TargetOf(ref)
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ('comment', $1, $2, $3, $4)
			on conflict do nothing`, id, target.Kind, target.ID, at); err != nil {
			return "", fmt.Errorf("write the comment's mention of %s %s: %w", target.Kind, target.ID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit the comment on %s: %w", fileRefKey, err)
	}
	return id, nil
}

func (w *ReferencesAccessWorld) address(label string) string {
	if address, held := w.addresses[label]; held {
		return address
	}
	return w.full.addresses[label]
}

type referencesAccessNode struct {
	label    string
	readable bool
}

// Reads are the reads c-access sends a database of this world's seed, each addressed to the node
// its label names as this database holds it, or, for a node only the full seed holds, at the
// address the full seed's database holds it at, which names no row here.
func (w *ReferencesAccessWorld) Reads() []ReferencesAccessRead {
	var reads []ReferencesAccessRead
	trees := []http.Header{nil, {referencesAccessTreeHeader: {"1"}}}
	readers := []string{ReferencesAccessFirstReader, ReferencesAccessSecondReader, ReferencesAccessThirdReader}
	nodes := []referencesAccessNode{{"X", true}, {"Y", true}, {"Z", true}, {"retired document", true}, {"L1", true}, {"L2", true}, {"L3", true},
		{"anchored comment", true}, {"pointers block", true}, {"finding of PUB", true},
		{"P3", false}, {"comment of P", false}, {"comment of P block", false}, {"comment of P block, pinned past its revision", false},
		{"comment of P, a block it does not hold", false}, {"deleted comment of P block", false}, {"ask of P", false}, {"ask of P block", false},
		{"message of P", false}, {"second message of P", false}, {"second message of P block", false}, {"component of P", false},
		{"constraint of P", false}, {"result on the child of X", false}, {"result on X", false}, {"direct message", false},
		{"conversation file", false}, {"conversation's comment", false}, {"conversation's comment block", false},
		{"third moved document block", false}, {"lens of P", false}, {"finding of P", false}, {"risk of P", false}}
	backlinks := []string{"X", "Y", "Z", "L1", "L2", "L3"}
	if w.seed == referencesAuthorHalfSeed {
		nodes, backlinks = []referencesAccessNode{{"finding of PUB", true}}, nil
		readers = readers[:2]
	}
	for _, node := range nodes {
		address := w.readAddress(node.label)
		for _, version := range []string{"v1", "v2"} {
			for _, direction := range []string{"to", "from"} {
				if w.seed == referencesAuthorHalfSeed && direction == "from" {
					continue
				}
				for _, header := range trees {
					for _, reader := range readers {
						reads = append(reads, ReferencesAccessRead{
							Name: fmt.Sprintf("GET /api/%s/references %s=%s as %s%s%s",
								version, direction, node.label, reader, treesName(header), w.pairName()),
							Method: http.MethodGet, Path: "/api/" + version + "/references?" + direction + "=" + url.QueryEscape(address),
							Login: reader, Header: header, Readable: node.readable, FirstReaderStatus: w.firstReaderStatus(node.label, direction),
						})
					}
				}
			}
		}
	}
	if w.seed == referencesAccessSeed {
		for offset := 0; offset <= w.full.windows; offset++ {
			for _, header := range trees {
				for _, reader := range readers {
					reads = append(reads, ReferencesAccessRead{
						Name:   fmt.Sprintf("GET /api/v2/references to=X limit=1 offset=%d as %s%s", offset, reader, treesName(header)),
						Method: http.MethodGet, Path: fmt.Sprintf("/api/v2/references?limit=1&offset=%d&to=%s", offset, url.QueryEscape(w.readAddress("X"))),
						Login: reader, Header: header, Readable: true, FirstReaderStatus: http.StatusOK,
					})
				}
			}
		}
	}
	for _, issue := range backlinks {
		key := w.keys[issue]
		routes := []struct{ name, path string }{{"GET /api/v1/issues/{key}/references", "/api/v1/issues/" + key + "/references"}}
		for _, relation := range []string{"links", "linked_from", "members"} {
			routes = append(routes, struct{ name, path string }{
				"GET /api/v2/issues/{key}/references relation=" + relation, "/api/v2/issues/" + key + "/references?relation=" + relation,
			})
		}
		for _, route := range routes {
			for _, header := range trees {
				for _, reader := range readers {
					reads = append(reads, ReferencesAccessRead{
						Name:   fmt.Sprintf("%s of %s as %s%s", route.name, issue, reader, treesName(header)),
						Method: http.MethodGet, Path: route.path, Login: reader, Header: header, Backlinks: true, Readable: true, FirstReaderStatus: http.StatusOK,
					})
				}
			}
		}
	}
	return reads
}

// firstReaderStatus is the status the first reader's whole read of the node at label, in
// direction, answers on the full seed: 200, but 404 for an address no reader's read takes there. A
// revision past the comment's current one, a block id the comment does not hold and a block of
// the deleted comment name no block. The third moved document's move rewrote its row, as
// c-access's seed moves a document, and wrote no move tuple, so the address its block had before
// the move names no document. An outbound read resolves no result node, since only an inbound
// read asks the loaders for results (refs.WithResultNodes).
func (w *ReferencesAccessWorld) firstReaderStatus(label, direction string) int {
	switch label {
	case "comment of P block, pinned past its revision", "comment of P, a block it does not hold", "deleted comment of P block",
		"third moved document block":
		return http.StatusNotFound
	case "result on the child of X", "result on X":
		if direction == "from" {
			return http.StatusNotFound
		}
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
	case "comment of P, a block it does not hold":
		return w.address("comment of P") + "#b-the-block-it-does-not-hold"
	case "comment of P block", "deleted comment of P block", "ask of P block", "second message of P block", "conversation's comment block":
		return w.itemBlockAddress(strings.TrimSuffix(label, " block"))
	}
	return w.address(label)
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
	referencesAccessIssueKey = regexp.MustCompile(`\b(?:` + referencesAccessPublic + `|` + referencesAccessPrivate + `)-[1-9][0-9]*\b`)
	referencesAccessTime     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	referencesAccessListed   = []string{"links", "linked_from", "members"}
)

// Normalize answers status and body as a comparison of c-access reads them: each id and issue key
// a server assigned replaced by the label of the seed row that holds it, from the full seed's
// labels and this world's own, each time by the labelled write of this database it falls in, and
// each source_seq by the labelled write that appended its event; a value no label names is
// marked UNLABELLED. A time before the seed's first write is a value the schema's migrations wrote,
// such as the lens catalogue's, which every database holds alike, and stays as written. Each list
// the backlinks read orders by an id a server assigned (links, linked_from and members, and the
// items of a page of its rows) is sorted again by node kind and label; every other order stays as
// answered.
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
			if rows, ok := object[name].([]any); ok {
				slices.SortStableFunc(rows, func(a, b any) int { return strings.Compare(listedKey(a), listedKey(b)) })
			}
		}
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return []byte(strconv.Itoa(status) + " " + err.Error())
	}
	return []byte(strconv.Itoa(status) + " " + string(encoded))
}

func listedKey(row any) string {
	object, ok := row.(map[string]any)
	if !ok {
		return ""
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
	if err != nil {
		return "{UNLABELLED time " + written + "}"
	}
	switch {
	case len(w.marks) == 0 || !at.Before(w.end.at):
		return "{UNLABELLED time " + written + "}"
	case at.Before(w.marks[0].at):
		return "{time before the seed " + written + "}"
	}
	label := w.marks[0].label
	for _, mark := range w.marks {
		if at.Before(mark.at) {
			break
		}
		label = mark.label
	}
	return "{time of " + label + "}"
}

func (w *ReferencesAccessWorld) eventLabel(number json.Number) any {
	event, err := number.Int64()
	if err != nil || len(w.marks) == 0 || event <= w.marks[0].event || event > w.end.event {
		return "{UNLABELLED source_seq " + number.String() + "}"
	}
	label := w.marks[0].label
	for _, mark := range w.marks {
		if event <= mark.event {
			break
		}
		label = mark.label
	}
	return "{event of " + label + "}"
}
