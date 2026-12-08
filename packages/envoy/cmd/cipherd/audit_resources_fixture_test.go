//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// These recipes are fixture inputs, not observations. SQL constructs the unpublished values in
// the fixture connection. The reference uses the recipe, the whole-string redactor and
// encoding/json, never the native span helper, streaming serializer, or archive verifier.
type auditFixturePart struct {
	Text  string
	Count int
}
type auditFixtureMember struct {
	Key   []auditFixturePart
	Value auditFixtureValue
}
type auditFixtureValue struct {
	kind          byte
	parts         []auditFixturePart
	members       []auditFixtureMember
	elements      []auditFixtureValue
	repeat, depth int
	number        string
	boolean       bool
}
type auditFixture struct {
	Name, Kind string
	Detail     auditFixtureValue
}
type auditPublished struct {
	Identity audit.ProjectionIdentity
	Cursor   audit.Cursor
	Kind     string
	Actor    *string
}
type auditReference struct {
	Bytes  int64
	SHA256 [32]byte
}

func fixtureString(parts ...auditFixturePart) auditFixtureValue {
	return auditFixtureValue{kind: 's', parts: parts}
}
func fixtureText(s string) auditFixtureValue   { return fixtureString(auditFixturePart{s, 1}) }
func fixtureNumber(s string) auditFixtureValue { return auditFixtureValue{kind: 'n', number: s} }
func fixtureBool(v bool) auditFixtureValue     { return auditFixtureValue{kind: 'b', boolean: v} }
func fixtureNull() auditFixtureValue           { return auditFixtureValue{kind: '0'} }
func fixtureObject(m ...auditFixtureMember) auditFixtureValue {
	return auditFixtureValue{kind: 'o', members: m}
}
func fixtureArray(n int, v ...auditFixtureValue) auditFixtureValue {
	return auditFixtureValue{kind: 'a', repeat: n, elements: v}
}
func fixtureDeep(n int, v auditFixtureValue) auditFixtureValue {
	return auditFixtureValue{kind: 'd', depth: n, elements: []auditFixtureValue{v}}
}
func fixtureMember(k string, v auditFixtureValue) auditFixtureMember {
	return auditFixtureMember{Key: []auditFixturePart{{k, 1}}, Value: v}
}
func fixtureParts(parts []auditFixturePart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Count < 0 {
			panic("negative fixture repetition")
		}
		for range p.Count {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}
func auditFixtureLegacy128() auditFixture    { return auditFixtureLegacy("legacy-128", 128<<20) }
func auditFixtureLegacyLarger() auditFixture { return auditFixtureLegacy("legacy-larger", 160<<20) }
func auditFixtureLegacy(name string, n int) auditFixture {
	return auditFixture{Name: name, Kind: "audit.resource.fixture", Detail: fixtureObject(
		fixtureMember("huge", fixtureString(auditFixturePart{"q", n})),
		fixtureMember("rewind", auditRewindValue()),
		fixtureMember("unterminated", fixtureString(auditFixturePart{exportPEMHeader, 1}, auditFixturePart{"C ", 1 << 20})),
		fixtureMember("many", fixtureArray(4096, fixtureNumber("900719925474099312345678901234567890"), fixtureNumber("0.00000000000000000000000000000000000000000000000001"), fixtureBool(true), fixtureNull(), fixtureText("界\u0001\n\"\\<&>\u2028"))),
		auditFixtureMember{Key: []auditFixturePart{{"K", 300001}}, Value: fixtureText("large-key-value")},
	)}
}
func auditRewindValue() auditFixtureValue {
	return fixtureString(auditFixturePart{"-----BEGIN ", 1}, auditFixturePart{"AKIA", 1}, auditFixturePart{"A", 16}, auditFixturePart{" ", 1}, auditFixturePart{"A ", 4194304}, auditFixturePart{"x", 1})
}
func auditFixtureRewind() auditFixture {
	return auditFixture{Name: "measured-rewind", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("rewind", auditRewindValue()))}
}
func auditFixtureDeep(depth int) auditFixture {
	return auditFixture{Name: "deep-" + strconv.Itoa(depth), Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("deep", fixtureDeep(depth, fixtureNumber("0"))))}
}

// auditCompressibleBytes is the decoded length of the compressible fixture's one string: far
// above the run bound, and so near 64 MiB that a run holding it whole, its buffer grown by
// doubling, passes the 64-MiB RSS delta.
const auditCompressibleBytes = 60 << 20

// auditFixtureCompressible is a row small when stored and far above the run bound decoded: one
// string of auditCompressibleBytes of one byte, which lz4 TOAST compression stores in under
// 256 KiB (stageCompressedAuditFixture).
func auditFixtureCompressible() auditFixture {
	return auditFixture{Name: "compressible-60m", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("huge", fixtureString(auditFixturePart{"q", auditCompressibleBytes})))}
}

// stageCompressedAuditFixture stages f under the session's lz4 TOAST compression, which
// publishAuditFixture's INSERT ... SELECT keeps, the stored value copied as it is. A server
// without lz4 refuses the setting; f is then staged under its default, and the compressible row's
// precondition (resourceCompressibleRow) finds it stored too large.
func stageCompressedAuditFixture(t *testing.T, ctx context.Context, admin *pgx.Conn, f auditFixture) {
	t.Helper()
	_, setErr := admin.Exec(ctx, "set default_toast_compression = lz4")
	stageAuditFixtures(t, ctx, admin, f)
	if setErr == nil {
		if _, err := admin.Exec(ctx, "reset default_toast_compression"); err != nil {
			t.Fatal(err)
		}
	}
}

// resourceRunTailRows is how many small rows follow the run-served replay candidate: enough
// native rows that a run's cursor is still reading them, its transaction open, while the
// candidate's projection runs.
const resourceRunTailRows = 24

// resourceRunReplayFixtures keeps the unfinished 24-KiB PEM candidate in the first row.
// Its judged-calls prepass crosses the 16-span window, forcing a native backward MOVE
// when the per-row reader returns to the calls. The row stays below the run bound.
// Each of the three call objects contributes 14 spans. The array's open and close are
// 43 ordinals apart, so its first item cannot remain in the close's 16-span window.
// The tail rows keep a run reading later rows while the candidate's projection runs.
func resourceRunReplayFixtures() []auditFixture {
	fs := []auditFixture{{Name: "run-replay-candidate", Kind: string(audit.KindRequestJudged), Detail: fixtureObject(
		fixtureMember("candidate", fixtureString(auditFixturePart{"-----BEGIN ", 1}, auditFixturePart{"A ", 12 << 10}, auditFixturePart{"x", 1})),
		fixtureMember("calls", fixtureArray(1,
			fixtureObject(fixtureMember("key", fixtureText("call-1")), fixtureMember("verdict", fixtureText("deny")), fixtureMember("reason", fixtureText("first fixture reason"))),
			fixtureObject(fixtureMember("key", fixtureText("call-2")), fixtureMember("verdict", fixtureText("allow")), fixtureMember("reason", fixtureText("second fixture reason"))),
			fixtureObject(fixtureMember("key", fixtureText("call-3")), fixtureMember("verdict", fixtureText("deny")), fixtureMember("reason", fixtureText("third fixture reason"))),
		)),
	)}}
	for i := range resourceRunTailRows {
		fs = append(fs, auditFixture{Name: "run-replay-tail-" + strconv.Itoa(i), Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("run tail row")))})
	}
	return fs
}

// Exercise the real per-row oracle's boundary, not a pure-reader replay count.
// The candidate's calls prepass must outlive the last native 16-span FETCH window.
func TestAuditRunReplayCandidateRequiresNativeRewind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := storetest.URL(t)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	fixture := resourceRunReplayFixtures()[0]
	stageAuditFixtures(t, ctx, admin, fixture)
	published := publishAuditFixture(t, ctx, admin, fixture.Name)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the fixture database URL does not parse")
	}
	relay := pgrelay.Start(t, u.Host)
	through, err := relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exportPerRowProjection(t, ctx, st, published.Identity, make([]byte, 8<<20))
	moves, back := resourceFillMovesBack(relay.Statements())
	if back == 0 {
		t.Fatalf("candidate sent %d native MOVEs, none backward; its replay stayed inside the last FETCH", moves)
	}
}

type fixtureSQL struct{ args []any }

func (s *fixtureSQL) arg(v any) string {
	s.args = append(s.args, v)
	return "$" + strconv.Itoa(len(s.args))
}
func (s *fixtureSQL) text(parts []auditFixturePart) string {
	if len(parts) == 0 {
		return "''::text"
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = "repeat(" + s.arg(p.Text) + "::text," + s.arg(p.Count) + "::integer)"
	}
	return "(" + strings.Join(out, "||") + ")"
}
func (s *fixtureSQL) value(v auditFixtureValue) string {
	switch v.kind {
	case 's':
		return "to_jsonb(" + s.text(v.parts) + ")"
	case 'n':
		return "to_jsonb(" + s.arg(v.number) + "::numeric)"
	case 'b':
		return "to_jsonb(" + s.arg(v.boolean) + "::boolean)"
	case '0':
		return "'null'::jsonb"
	case 'o':
		args := make([]string, 0, 2*len(v.members))
		for _, m := range v.members {
			args = append(args, s.text(m.Key), s.value(m.Value))
		}
		return "jsonb_build_object(" + strings.Join(args, ",") + ")"
	case 'a':
		elems := make([]string, len(v.elements))
		for i, e := range v.elements {
			elems[i] = s.value(e)
		}
		return "(select coalesce(jsonb_agg(e.v order by g.n,e.n),'[]'::jsonb) from generate_series(1," + s.arg(v.repeat) + "::int) g(n) cross join jsonb_array_elements(jsonb_build_array(" + strings.Join(elems, ",") + ")) with ordinality e(v,n))"
	case 'd':
		return "(repeat('['," + s.arg(v.depth) + "::int)||(" + s.value(v.elements[0]) + ")::text||repeat(']'," + s.arg(v.depth) + "::int))::jsonb"
	}
	panic("invalid fixture value")
}
func stageAuditFixtures(t *testing.T, ctx context.Context, admin *pgx.Conn, fs ...auditFixture) {
	t.Helper()
	if _, err := admin.Exec(ctx, `create table if not exists audit_fixture_staging(name text primary key,kind text not null,actor text not null,detail jsonb not null)`); err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		// Every staged fixture's actor is "fixture".
		actor := "fixture"
		s := &fixtureSQL{}
		name, k, a := s.arg(f.Name), s.arg(f.Kind), s.arg(actor)
		detail := s.value(f.Detail)
		if _, err := admin.Exec(ctx, "insert into audit_fixture_staging values("+name+","+k+","+a+","+detail+")", s.args...); err != nil {
			t.Fatalf("stage fixture %s: %v", f.Name, err)
		}
	}
}
func publishAuditFixture(t *testing.T, ctx context.Context, admin *pgx.Conn, name string) auditPublished {
	t.Helper()
	var p auditPublished
	var gen uuid.UUID
	var xid string
	var actor string
	// This is the preceding writer's shape. The expanded defaults supply generation, xid and at;
	// facts remains SQL NULL. No cursor or default is changed to make this row selectable.
	err := admin.QueryRow(ctx, `insert into audit(kind,actor,detail) select kind,actor,detail from audit_fixture_staging where name=$1 returning source_generation,id,at,xact_id::text,kind,actor`, name).Scan(&gen, &p.Identity.AuditID, &p.Identity.At, &xid, &p.Kind, &actor)
	if err != nil {
		t.Fatalf("publish fixture %s: %v", name, err)
	}
	p.Identity.SourceGeneration = [16]byte(gen)
	p.Identity.At = p.Identity.At.UTC()
	p.Actor = &actor
	x, err := strconv.ParseUint(xid, 10, 64)
	if err != nil {
		t.Fatal("expanded default returned no decimal xid")
	}
	p.Cursor = audit.Cursor{Generation: audit.SourceGeneration(gen), Phase: audit.CursorXact, XactID: x, AuditID: p.Identity.AuditID}
	return p
}
func (f auditFixture) writeReference(w io.Writer, p auditPublished) error {
	header := fmt.Sprintf(`{"source_generation":%q,"audit_id":%d,"at":%q,"xact_id":%q,"kind":%q,"enrollment_id":null,"request_id":null,"grant_id":null,"actor":`, p.Cursor.Generation.String(), p.Identity.AuditID, p.Identity.At.UTC().Format(time.RFC3339Nano), strconv.FormatUint(p.Cursor.XactID, 10), p.Kind)
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	actor := "fixture"
	if p.Actor != nil {
		actor = *p.Actor
	}
	a, _ := json.Marshal(actor)
	if _, err := w.Write(a); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `,"detail":`); err != nil {
		return err
	}
	// This independent recipe redacts every detail string and keeps every key.
	// The judged replay fixture uses plain values in kept fields, so its field rules agree.
	if err := f.Detail.write(w, true); err != nil {
		return err
	}
	_, err := io.WriteString(w, `,"facts":null}`)
	return err
}
func (v auditFixtureValue) write(w io.Writer, redact bool) error {
	put := func(s string) error { _, err := io.WriteString(w, s); return err }
	switch v.kind {
	case 's':
		s := fixtureParts(v.parts)
		if redact {
			s = (audit.Redactor{}).Text(s).String()
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	case 'n':
		return put(v.number)
	case 'b':
		return put(strconv.FormatBool(v.boolean))
	case '0':
		return put("null")
	case 'o':
		type item struct {
			k string
			v auditFixtureValue
		}
		items := make([]item, len(v.members))
		for i, m := range v.members {
			items[i] = item{fixtureParts(m.Key), m.Value}
		}
		slices.SortFunc(items, func(a, b item) int {
			if len(a.k) != len(b.k) {
				return len(a.k) - len(b.k)
			}
			return strings.Compare(a.k, b.k)
		})
		if err := put("{"); err != nil {
			return err
		}
		for i, m := range items {
			if i > 0 {
				if err := put(","); err != nil {
					return err
				}
			}
			k, _ := json.Marshal(m.k)
			if _, err := w.Write(k); err != nil {
				return err
			}
			if err := put(":"); err != nil {
				return err
			}
			if err := m.v.write(w, redact); err != nil {
				return err
			}
		}
		return put("}")
	case 'a':
		if err := put("["); err != nil {
			return err
		}
		first := true
		for range v.repeat {
			for _, e := range v.elements {
				if !first {
					if err := put(","); err != nil {
						return err
					}
				}
				first = false
				if err := e.write(w, redact); err != nil {
					return err
				}
			}
		}
		return put("]")
	case 'd':
		if err := put(strings.Repeat("[", v.depth)); err != nil {
			return err
		}
		if err := v.elements[0].write(w, redact); err != nil {
			return err
		}
		return put(strings.Repeat("]", v.depth))
	}
	return errors.New("invalid fixture reference kind")
}

type auditCountWriter struct {
	Writer io.Writer
	N      int64
}

func (w *auditCountWriter) Write(p []byte) (int, error) {
	n, e := w.Writer.Write(p)
	w.N += int64(n)
	return n, e
}
func (f auditFixture) reference(p auditPublished) auditReference {
	h := sha256.New()
	w := &auditCountWriter{Writer: h}
	if err := f.writeReference(w, p); err != nil {
		panic(err)
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return auditReference{Bytes: w.N, SHA256: sum}
}

// readArchivedRow reconstructs from the stored framing independently of the verifier. It checks
// each record's declared byte count and digest before returning its form.
func readArchivedRow(stand *gcstest.GCS, indexKey string, row audit.Cursor, w io.Writer) (string, error) {
	obj, ok := stand.Inspect(indexKey)
	if !ok {
		return "", errors.New("index missing")
	}
	records, err := resourceIndexRecords(obj.Body)
	if err != nil {
		return "", err
	}
	for _, rec := range records {
		if rec.Cursor != row.Position() {
			continue
		}
		h := sha256.New()
		cw := &auditCountWriter{Writer: io.MultiWriter(w, h)}
		switch rec.Form {
		case "inline":
			if _, err := cw.Write(rec.Row); err != nil {
				return "", err
			}
		case "manifest":
			prefix := exportRowPrefix(row)
			manifest, ok := stand.Inspect(prefix + "manifest.json")
			if !ok {
				return "", errors.New("manifest missing")
			}
			var m struct {
				Bytes, Fragments int64
				FragmentBytes    int64 `json:"fragment_bytes"`
				Prefix, SHA256   string
			}
			if err := json.Unmarshal(manifest.Body, &m); err != nil {
				return "", err
			}
			if m.Bytes != rec.Bytes || m.FragmentBytes != audit.ProjectionFragmentBytes || m.Prefix != prefix || m.SHA256 != rec.SHA256 || m.Fragments != (rec.Bytes+audit.ProjectionFragmentBytes-1)/audit.ProjectionFragmentBytes {
				return "", errors.New("manifest differs from record")
			}
			for i := int64(0); i < m.Fragments; i++ {
				part, ok := stand.Inspect(prefix + "part-" + strconv.FormatInt(i, 10))
				if !ok {
					return "", errors.New("fragment missing")
				}
				want := int64(audit.ProjectionFragmentBytes)
				if i == m.Fragments-1 {
					want = rec.Bytes - i*audit.ProjectionFragmentBytes
				}
				if int64(len(part.Body)) != want {
					return "", errors.New("fragment length differs")
				}
				if _, err := cw.Write(part.Body); err != nil {
					return "", err
				}
			}
		default:
			return "", errors.New("unknown row form")
		}
		if cw.N != rec.Bytes || hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
			return "", errors.New("reconstructed row length or digest differs")
		}
		return rec.Form, nil
	}
	return "", errors.New("index has no selected row")
}

type resourceIndexRecord struct {
	Form, Cursor, SHA256 string
	Bytes                int64
	Row                  []byte
}

// The envelope has fixed-width cursor, length and digest fields. Do not ask encoding/json to
// skip its row token: that would reintroduce its 10,000-depth cap into the independent read.
func resourceIndexRecords(body []byte) ([]resourceIndexRecord, error) {
	var out []resourceIndexRecord
	take := func(n int) ([]byte, bool) {
		if n < 0 || len(body) < n {
			return nil, false
		}
		v := body[:n]
		body = body[n:]
		return v, true
	}
	literal := func(s string) bool {
		if !bytes.HasPrefix(body, []byte(s)) {
			return false
		}
		body = body[len(s):]
		return true
	}
	for len(body) > 0 {
		var r resourceIndexRecord
		if literal(`{"form":"inline","cursor":"`) {
			r.Form = "inline"
		} else if literal(`{"form":"manifest","cursor":"`) {
			r.Form = "manifest"
		} else {
			return nil, errors.New("invalid independent index record form")
		}
		cursor, ok := take(audit.CursorPositionBytes)
		if !ok || !literal(`","bytes":"`) {
			return nil, errors.New("short cursor envelope")
		}
		r.Cursor = string(cursor)
		width, ok := take(19)
		if !ok || !literal(`","sha256":"`) {
			return nil, errors.New("short byte-count envelope")
		}
		size, err := strconv.ParseInt(string(width), 10, 64)
		if err != nil || size < 1 {
			return nil, errors.New("invalid byte-count envelope")
		}
		r.Bytes = size
		sum, ok := take(64)
		if !ok {
			return nil, errors.New("short digest envelope")
		}
		r.SHA256 = string(sum)
		if r.Form == "inline" {
			if !literal(`","row":`) || size > int64(len(body)) {
				return nil, errors.New("short inline row")
			}
			r.Row, ok = take(int(size))
			if !ok || !literal("}\n") {
				return nil, errors.New("inline row boundary differs")
			}
		} else if !literal("\"}\n") {
			return nil, errors.New("manifest record boundary differs")
		}
		out = append(out, r)
	}
	return out, nil
}
