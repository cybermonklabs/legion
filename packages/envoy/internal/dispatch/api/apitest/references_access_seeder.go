package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
// write began in the database's clock, event log and tuple log.
type ReferencesAccessWorld struct {
	seed            string
	full            *ReferencesAccessWorld
	addresses       map[string]string
	keys            map[string]string
	documents       map[string]string
	blocks          map[string][]string
	values          map[string]string
	marks           []referencesAccessMark
	kept            any
	scalars         map[string]referencesAccessScalar
	scalarTimes     map[time.Time]string
	scalarSequences map[int64]string
}

type referencesAccessMark struct {
	label string
	at    time.Time
	event int64
	tuple int64
}

const (
	referencesAccessPrivate    = "PRIV"
	referencesAccessPublic     = "PUB"
	referencesAccessTreeHeader = "Dispatch-Trees"
)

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

func (s *referencesAccessSeeder) projects(third bool) {
	s.t.Helper()
	s.project("project PUB", referencesAccessPublic)
	s.project("project P", referencesAccessPrivate)
	s.write("P made private", false, func() {
		s.exec("make P private", `update projects set owner = $1, visibility = 'private' where key = $2`, ReferencesAccessFirstReader, referencesAccessPrivate)
		s.exec("name the first reader on P's list", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $2::text))`, referencesAccessPrivate, ReferencesAccessFirstReader)
	})
	s.readers(third)
}

func (s *referencesAccessSeeder) finish() *ReferencesAccessWorld {
	s.t.Helper()
	world := s.world
	s.labelBlocks()
	world.scalars = scalarsFromInventory(s.inventoryScalars())
	s.exec("gather the seed's statistics", `analyze`)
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
	if err := s.database.QueryRow(s.t.Context(), `select clock_timestamp(), coalesce((select max(id) from events), 0), coalesce((select max(seq) from graph_tuples), 0)`).Scan(&mark.at, &mark.event, &mark.tuple); err != nil {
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

func (s *referencesAccessSeeder) holdStored(label, kind, id string) {
	s.value(id, label)
	s.hold(label, refs.StoreRef(kind, id))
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

func (w *ReferencesAccessWorld) address(label string) string {
	if address, held := w.addresses[label]; held {
		return address
	}
	return w.full.addresses[label]
}

func treesName(header http.Header) string {
	if header == nil {
		return ""
	}
	return ", " + referencesAccessTreeHeader + ": 1"
}

var (
	referencesAccessUUID     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	referencesAccessIssueKey = regexp.MustCompile(`\b(?:` + referencesAccessPublic + `|` + referencesAccessPrivate + `)-[1-9][0-9]*\b`)
	referencesAccessTime     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	referencesAccessListed   = []string{"links", "linked_from", "members"}
)

// Normalize answers status and body as a comparison of c-access reads them: each id and issue key
// a server assigned replaced by the label of the seed row that holds it, from the full seed's
// labels and this world's own. Times and source_seq values use only the exact stored local
// inventory frozen by PrepareReferencesAccessScalars; a value no label names is marked
// UNLABELLED. Each list the backlinks read orders by an id a server assigned (links, linked_from
// and members, and the items of a page of its rows) is sorted again by node kind and label; every
// other order stays as answered.
func (w *ReferencesAccessWorld) Normalize(status int, body []byte) []byte {
	labels := w.labels()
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

func (w *ReferencesAccessWorld) labels() map[string]string {
	labels := maps.Clone(w.full.values)
	maps.Copy(labels, w.values)
	return labels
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
