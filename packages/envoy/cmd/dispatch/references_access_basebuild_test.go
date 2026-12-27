//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/textproto"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testpool"
)

const (
	referencesAccessSigningKey = "references-access-signing-key"
	apiTestServerSettle        = 20 * time.Millisecond
)

// TestTheReferencesReadsAnswerAsTheMergeBaseWithoutTheRowsTheReaderMayNotRead is Part 2 of
// c-access. Three Dispatch processes, each on an empty database of its own, take c-access's world
// through their own HTTP routes and databases: this build on the seed, the build of the merge base
// that BASELINE_SHA names on the seed, and that build on the seed without the rows the second
// reader may not read. Each read is paired with the read of the same name of the other world, and
// each answer is normalized by the world that seeded its database. Each answer the first reader
// gets from this build must be the merge base's on the seed, and each answer the second reader
// gets from it must be the merge base's on the seed without those rows, apart from the
// question_document of the anchored comment (apitest.TakeOwnAnchorDocuments): this build answers it
// null, and the merge base answers the spec of the comment's own issue without the rows and, on the
// seed, null or the document the reader may not read, never that spec. Before it compares, it
// logs each read whose answer at the merge base without the second reader's rows lists Y, and the
// merge base's backlinks answers of X and Y to the second reader on the seed, with each value in
// them that names the private project.
func TestTheReferencesReadsAnswerAsTheMergeBaseWithoutTheRowsTheReaderMayNotRead(t *testing.T) {
	older := baseBuild(t)
	head := startReferencesAccessArm(t, "this build on the seed", "")
	t.Logf("%s is this working copy's build; HEAD is %s", head.name, testbaseline.Git(t, ".", "rev-parse", "HEAD"))
	base := startReferencesAccessArm(t, "the merge base on the seed", older)
	without := startReferencesAccessArm(t, "the merge base on the seed without the second reader's rows", older)

	headWorld := apitest.SeedReferencesAccess(t, head, head.pool)
	baseWorld := apitest.SeedReferencesAccess(t, base, base.pool)
	withoutWorld := apitest.SeedReferencesAccessWithout(t, without, without.pool, headWorld)
	apitest.PrepareReferencesAccessScalars(t, headWorld, baseWorld, withoutWorld)

	first := readReferencesAccessPair(t, apitest.ReferencesAccessFirstReader, headWorld, head, baseWorld, base)
	second := readReferencesAccessPair(t, apitest.ReferencesAccessSecondReader, headWorld, head, withoutWorld, without)
	logTheReadsThatListY(t, second)
	logTheBaseBacklinksOfXAndY(t, baseWorld, base)

	second.takeOwnAnchorDocuments(t)
	for _, read := range baseWorld.Reads() {
		if read.Login == apitest.ReferencesAccessSecondReader {
			answer := base.answer(t, baseWorld, read)
			apitest.TakeOwnAnchorDocuments(t, base.name, read, answer.normalized, apitest.OwnAnchorUnreadable, apitest.OwnAnchorNamed)
		}
	}

	first.compare(t)
	second.compare(t)
}

type referencesAccessArm struct {
	name   string
	server *dispatchProcess
	pool   *pgxpool.Pool
}

func startReferencesAccessArm(t *testing.T, name, binary string) *referencesAccessArm {
	t.Helper()
	databaseURL := storetest.Empty(t)
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open %s's own connections: %v", name, err)
	}
	t.Cleanup(pool.Close)
	server := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: binary, SigningKey: referencesAccessSigningKey, SettleDelay: apiTestServerSettle,
	})
	server.waitHealthy(t)
	t.Logf("%s serves %s", name, costDatabaseName(databaseURL))
	return &referencesAccessArm{name: name, server: server, pool: pool}
}

func (a *referencesAccessArm) Do(t testing.TB, method, path string, body any, login string, header http.Header) (int, []byte) {
	t.Helper()
	var sent string
	switch body := body.(type) {
	case nil:
	case []byte:
		sent = string(body)
	default:
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
		sent = string(encoded)
	}
	asked := make(http.Header, len(header)+1)
	for name, values := range header {
		asked[textproto.CanonicalMIMEHeaderKey(name)] = values
	}
	if login != "" {
		asked.Set("X-Dispatch-User", login)
	}
	answer, err := a.server.trySend(method, path, sent, asked)
	if err != nil {
		t.Fatalf("%s: %s %s: %v\n%s\n%s", a.name, method, path, err, dispatchOutputHeading, a.server.Output.String())
	}
	if answer.status >= http.StatusInternalServerError {
		t.Logf("%s answered %s %s with %d. %s", a.name, method, path, answer.status, a.server.exitCause())
	}
	return answer.status, answer.body
}

type referencesAccessAnswer struct {
	read       apitest.ReferencesAccessRead
	status     int
	normalized []byte
}

func (a *referencesAccessArm) answer(t *testing.T, world *apitest.ReferencesAccessWorld, read apitest.ReferencesAccessRead) referencesAccessAnswer {
	t.Helper()
	status, body := a.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
	return referencesAccessAnswer{read: read, status: status, normalized: world.Normalize(status, body)}
}

type referencesAccessPair struct {
	reader, against string
	head, other     []referencesAccessAnswer
}

func readReferencesAccessPair(
	t *testing.T, reader string, headWorld *apitest.ReferencesAccessWorld, head *referencesAccessArm,
	otherWorld *apitest.ReferencesAccessWorld, other *referencesAccessArm,
) referencesAccessPair {
	t.Helper()
	pair := referencesAccessPair{reader: reader, against: other.name}
	unpaired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range otherWorld.Reads() {
		if read.Login == reader {
			unpaired[read.Name] = read
		}
	}
	for _, read := range headWorld.Reads() {
		if read.Login != reader {
			continue
		}
		paired, ok := unpaired[read.Name]
		if !ok {
			t.Errorf("%s: the world of %s sends no read of that name", read.Name, other.name)
			continue
		}
		delete(unpaired, read.Name)
		pair.head = append(pair.head, head.answer(t, headWorld, read))
		pair.other = append(pair.other, other.answer(t, otherWorld, paired))
	}
	for _, name := range slices.Sorted(maps.Keys(unpaired)) {
		t.Errorf("%s: the world of %s sends a read this build's world does not", name, other.name)
	}
	return pair
}

func (p referencesAccessPair) takeOwnAnchorDocuments(t *testing.T) {
	t.Helper()
	for index := range p.head {
		head, other := &p.head[index], &p.other[index]
		head.normalized = apitest.TakeOwnAnchorDocuments(t, "this build on the seed", head.read, head.normalized, apitest.OwnAnchorUnreadable)
		other.normalized = apitest.TakeOwnAnchorDocuments(t, p.against, other.read, other.normalized, apitest.OwnAnchorLeftOut)
	}
}

func (p referencesAccessPair) compare(t *testing.T) {
	t.Helper()
	alike := 0
	for index, head := range p.head {
		other := p.other[index]
		for _, answer := range []referencesAccessAnswer{head, other} {
			if bytes.Contains(answer.normalized, []byte("{UNLABELLED")) {
				t.Errorf("%s: an answer names a value no seed label names: %s", head.read.Name, answer.normalized)
			}
		}
		if p.reader == apitest.ReferencesAccessFirstReader && head.status != head.read.FirstReaderStatus {
			t.Errorf("%s answers the first reader %d at the head on the seed, want %d: %s", head.read.Name, head.status, head.read.FirstReaderStatus, head.normalized)
		}
		if !bytes.Equal(head.normalized, other.normalized) {
			t.Errorf("%s answers otherwise at the head on the seed than %s: %s",
				head.read.Name, p.against, referencesAccessDifference(head.normalized, other.normalized))
			continue
		}
		alike++
		t.Logf("%s answers %d at the head on the seed, as %s", head.read.Name, head.status, p.against)
		if head.read.Readable && (head.status < 200 || head.status > 299) {
			t.Errorf("%s reads a node the second reader may read and errs alike at the head on the seed and %s: %s",
				head.read.Name, p.against, head.normalized)
		}
	}
	t.Logf("%d of %s's %d reads answer at the head on the seed as %s", alike, p.reader, len(p.head), p.against)
}

func logTheReadsThatListY(t *testing.T, pair referencesAccessPair) {
	t.Helper()
	listing := 0
	for _, answer := range pair.other {
		_, body, _ := bytes.Cut(answer.normalized, []byte(" "))
		named := referencesAccessNamed(body, func(value string) bool { return strings.Contains(value, "{Y}") })
		if len(named) == 0 {
			continue
		}
		listing++
		t.Logf("%s (%s %s) lists Y at %s: %s", answer.read.Name, answer.read.Method, answer.read.Path, pair.against, strings.Join(named, "; "))
	}
	t.Logf("%d of %s's %d reads list Y at %s", listing, pair.reader, len(pair.other), pair.against)
}

func logTheBaseBacklinksOfXAndY(t *testing.T, world *apitest.ReferencesAccessWorld, base *referencesAccessArm) {
	t.Helper()
	private := referencesAccessOfThePrivateProjects(t, base)
	for _, read := range world.Reads() {
		ofXOrY := strings.Contains(read.Name, " of X as ") || strings.Contains(read.Name, " of Y as ")
		if !read.Backlinks || read.Login != apitest.ReferencesAccessSecondReader || !ofXOrY {
			continue
		}
		status, body := base.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
		named := referencesAccessNamed(body, private)
		if len(named) == 0 {
			named = []string{"nothing"}
		}
		t.Logf("%s (%s %s) at %s answers %d; what it names of the private project, as the server sent it: %s\nnormalized: %s",
			read.Name, read.Method, read.Path, base.name, status, strings.Join(named, "; "), world.Normalize(status, body))
	}
}

func referencesAccessOfThePrivateProjects(t *testing.T, arm *referencesAccessArm) func(string) bool {
	t.Helper()
	var keys, ids []string
	if err := arm.pool.QueryRow(t.Context(), `
		with private as (select key from projects where visibility = 'private')
		select coalesce((select array_agg(key order by key) from private), '{}'),
			coalesce((select array_agg(id order by id) from (
				select id from graph_nodes where project_key in (select key from private)
				union select id::text from artifacts where project_key in (select key from private)) held), '{}')`,
	).Scan(&keys, &ids); err != nil {
		t.Fatalf("read the private projects of %s and the ids of their rows: %v", arm.name, err)
	}
	if len(keys) == 0 {
		t.Fatalf("%s holds no private project, so no value of its answers names one", arm.name)
	}
	for index, key := range keys {
		keys[index] = regexp.QuoteMeta(key)
	}
	project := regexp.MustCompile(`\b(?:` + strings.Join(keys, "|") + `)\b`)
	return func(value string) bool {
		return project.MatchString(value) || slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(value, id) })
	}
}

func referencesAccessNamed(body []byte, names func(string) bool) []string {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		if names(string(body)) {
			return []string{"the body " + string(body)}
		}
		return nil
	}
	var named []string
	referencesAccessWalk("", decoded, names, &named)
	return named
}

func referencesAccessWalk(path string, value any, names func(string) bool, named *[]string) {
	switch value := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			referencesAccessWalk(strings.TrimPrefix(path+"."+key, "."), value[key], names, named)
		}
	case []any:
		for index, member := range value {
			referencesAccessWalk(fmt.Sprintf("%s[%d]", path, index), member, names, named)
		}
	case string:
		if names(value) {
			*named = append(*named, path+" = "+value)
		}
	}
}

func referencesAccessDifference(head, other []byte) string {
	headStatus, headBody, _ := bytes.Cut(head, []byte(" "))
	otherStatus, otherBody, _ := bytes.Cut(other, []byte(" "))
	if !bytes.Equal(headStatus, otherStatus) {
		return fmt.Sprintf("status %s at the head, %s at the merge base", headStatus, otherStatus)
	}
	var headValue, otherValue any
	if json.Unmarshal(headBody, &headValue) != nil || json.Unmarshal(otherBody, &otherValue) != nil {
		return fmt.Sprintf("the body: %s at the head, %s at the merge base",
			referencesAccessShort(string(headBody)), referencesAccessShort(string(otherBody)))
	}
	return referencesAccessFirstDifference("", headValue, otherValue)
}

func referencesAccessFirstDifference(path string, head, other any) string {
	switch head := head.(type) {
	case map[string]any:
		if other, ok := other.(map[string]any); ok {
			keys := slices.Sorted(maps.Keys(head))
			for key := range other {
				if _, held := head[key]; !held {
					keys = append(keys, key)
				}
			}
			for _, key := range keys {
				if difference := referencesAccessFirstDifference(strings.TrimPrefix(path+"."+key, "."), head[key], other[key]); difference != "" {
					return difference
				}
			}
			return ""
		}
	case []any:
		if other, ok := other.([]any); ok {
			if len(head) != len(other) {
				return fmt.Sprintf("%s: %d rows at the head, %d at the merge base", path, len(head), len(other))
			}
			for index := range head {
				if difference := referencesAccessFirstDifference(fmt.Sprintf("%s[%d]", path, index), head[index], other[index]); difference != "" {
					return difference
				}
			}
			return ""
		}
	}
	if reflect.DeepEqual(head, other) {
		return ""
	}
	return fmt.Sprintf("%s: %s at the head, %s at the merge base", path, referencesAccessShort(head), referencesAccessShort(other))
}

func referencesAccessShort(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	if len(encoded) > 120 {
		return string(encoded[:120]) + "…"
	}
	return string(encoded)
}
