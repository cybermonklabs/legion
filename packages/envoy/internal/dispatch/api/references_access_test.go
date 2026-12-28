package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// referencesAccessConcurrentReads is how many of the comparison's read pairs are in flight at once:
// each pair is two independent GETs, and sent one at a time they hold the test past a case's
// 60-second cap (docs/testing/running-tests-with-bazel.md, "Case time caps").
const referencesAccessConcurrentReads = 4

type referencesAccessClient struct{ handler http.Handler }

func (c referencesAccessClient) Do(t testing.TB, method, path string, body any, login string, header http.Header) (int, []byte) {
	t.Helper()
	var reader io.Reader = http.NoBody
	switch body := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(body)
	default:
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[textproto.CanonicalMIMEHeaderKey(name)] = values
	}
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	return response.Code, response.Body.Bytes()
}

// TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead is Part 1 of
// c-access with a private project, over the nodes the second reader may read. Two servers, each on a
// database of its own, take c-access's seed and the same seed without the rows the second reader may
// not read, and each is sent its own world's whole reads, paired by name: every form of a read as the
// second reader, one form for each node as the first, and those of X as the third. Each answer
// of the second reader, normalized by its world, must be the same on both databases; the third
// reader's answers 403 on both; and a read must not err alike on both. The first reader may read every row, so her
// answers on the two databases differ: the comparison of hers must fail, or the normalizer erases a
// difference.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	full, without := referencesAccessArms(t, apitest.SeedReferencesAccess, seedReferencesAccessWithout)
	compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool {
		return read.Readable && !read.Backlinks && comparedOrOneControlForm(read, "X")
	})
	referencesAccessTimestampSwap(t, full.world, full.client)
}

// TestEachBacklinksAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead is Part 1 of
// c-access with a private project, over the backlinks read of each issue in each of its forms. Each
// answer of the second reader and of the third must be the same on both databases, and the second
// reader's reads must hold every readable row.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestEachBacklinksAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	full, without := referencesAccessArms(t, apitest.SeedReferencesAccess, seedReferencesAccessWithout)
	compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool {
		return read.Backlinks && comparedOrOneControlForm(read, "")
	})
	requireReadableRows(t, full)
}

// requireReadableRows holds the second reader's whole read and backlinks read of X, and of Y, to
// every row that links to the issue and that this reader may read. The comparison cannot tell a row
// that both databases leave out. The whole read names a comment, an ask or a message by its block and
// the backlinks read by itself, and the label stands in both.
func requireReadableRows(t *testing.T, full referencesAccessArm) {
	t.Helper()
	reads := map[string]apitest.ReferencesAccessRead{}
	for _, read := range full.world.Reads() {
		reads[read.Name] = read
	}
	for _, issue := range []string{"X", "Y"} {
		rows := full.world.Citing(issue)
		if len(rows) == 0 {
			t.Errorf("the seed holds no readable row that links to %s", issue)
		}
		for _, name := range []string{"GET /api/v1/references to=" + issue, "GET /api/v1/issues/{key}/references of " + issue} {
			read, held := reads[name+" as "+apitest.ReferencesAccessSecondReader]
			if !held {
				t.Errorf("the seed sends no read %q as the second reader", name)
				continue
			}
			answer := full.world.Normalize(read.Send(t, full.client))
			for _, row := range rows {
				if !bytes.Contains(answer, []byte(row)) {
					t.Errorf("%s leaves out %s, which links to %s and which its reader may read", read.Name, row, issue)
				}
			}
		}
	}
}

// TestAReferencesReadOfANodeTheReaderMayNotReadAnswersAsOneNoNodeHolds is Part 1 of c-access with a
// private project, over each node the second reader may not read: the full seed holds it and the
// other database holds no node at its address. Every form of a read is sent as the second reader. One
// form for each node as the first reader shows that the seed holds it, and the reads of one node as
// the third show the refusal, which the route answers before it looks for a node.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestAReferencesReadOfANodeTheReaderMayNotReadAnswersAsOneNoNodeHolds(t *testing.T) {
	full, without := referencesAccessArms(t, apitest.SeedReferencesAccess, seedReferencesAccessWithout)
	compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool {
		return !read.Readable && comparedOrOneControlForm(read, "P3")
	})
}

// TestEachReferencesAnswerIsItsAnswerWithoutTheItemsAnotherReserved is Part 1 of c-access with no
// private project, where the second reader reads every project and only the first reader's
// reservation decides: one database holds her reserved constraint, lens and finding and the other
// does not, and each answer of the second reader must be the same on both.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestEachReferencesAnswerIsItsAnswerWithoutTheItemsAnotherReserved(t *testing.T) {
	full, without := referencesAccessArms(t, apitest.SeedReferencesAuthorHalf, apitest.SeedReferencesAuthorHalfWithout)
	compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool { return comparedOrOneControlForm(read, "") })
}

func comparedOrOneControlForm(read apitest.ReferencesAccessRead, refusedNode string) bool {
	oneFormOfANode := read.Header == nil && strings.HasPrefix(read.Path, "/api/v1/references?to=")
	oneFormOfAnIssue := read.Header == nil && strings.HasSuffix(read.Path, "/references")
	refusedBeforeItsNodeIsRead := read.Login == apitest.ReferencesAccessThirdReader && !read.Backlinks
	switch {
	case read.Login == apitest.ReferencesAccessFirstReader:
		return oneFormOfANode || oneFormOfAnIssue
	case refusedBeforeItsNodeIsRead:
		return strings.Contains(read.Name, "="+refusedNode+" as ")
	}
	return true
}

func referencesAccessTimestampSwap(t *testing.T, world *apitest.ReferencesAccessWorld, client apitest.Client) {
	t.Helper()
	var path string
	for _, read := range world.Reads() {
		if read.Name == "GET /api/v1/references to=X as alice" {
			path = read.Path
			break
		}
	}
	if path == "" {
		t.Fatal("the seed has no first-reader read of X")
	}
	status, raw := client.Do(t, http.MethodGet, path, nil, apitest.ReferencesAccessFirstReader, nil)
	if status != http.StatusOK {
		t.Fatalf("read X for the timestamp substitution: %d %s", status, raw)
	}
	var answer struct {
		Node struct {
			MadeAt string `json:"made_at"`
		} `json:"node"`
		Edges []struct {
			Kind      string `json:"kind"`
			CreatedAt string `json:"created_at"`
			Node      struct {
				Ref string `json:"ref"`
			} `json:"node"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	for index, edge := range answer.Edges {
		if edge.Kind != "attached_to" || !strings.HasSuffix(edge.Node.Ref, "/spec") {
			continue
		}
		if answer.Node.MadeAt == "" || answer.Node.MadeAt == edge.CreatedAt {
			t.Fatalf("X and its spec need distinct stored times for the substitution: issue %q, spec %q", answer.Node.MadeAt, edge.CreatedAt)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		var edges []map[string]json.RawMessage
		if err := json.Unmarshal(body["edges"], &edges); err != nil {
			t.Fatal(err)
		}
		edges[index]["created_at"], _ = json.Marshal(answer.Node.MadeAt)
		body["edges"], _ = json.Marshal(edges)
		swapped, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		before, after := world.Normalize(status, raw), world.Normalize(status, swapped)
		if bytes.Contains(before, []byte("{UNLABELLED")) {
			t.Fatalf("the original X read has an uninventoried scalar: %s", before)
		}
		if bytes.Equal(before, after) {
			t.Fatal("replacing the spec edge's timestamp with X's distinct issue timestamp erased the difference")
		}
		t.Logf("the real-seed X/spec substitution changes normalized bytes: issue %s, spec %s", answer.Node.MadeAt, edge.CreatedAt)
		return
	}
	t.Fatal("the X read has no spec attachment for the timestamp substitution")
}

func seedReferencesAccessWithout(
	t testing.TB, client apitest.Client, database apitest.ReferencesAccessDatabase, full *apitest.ReferencesAccessWorld,
) *apitest.ReferencesAccessWorld {
	t.Helper()
	return apitest.SeedReferencesAccessWithout(t, client, database, full, graphstore.Write)
}

type referencesAccessArm struct {
	world  *apitest.ReferencesAccessWorld
	client referencesAccessClient
}

func referencesAccessArms(
	t *testing.T,
	seed func(testing.TB, apitest.Client, apitest.ReferencesAccessDatabase) *apitest.ReferencesAccessWorld,
	seedWithout func(testing.TB, apitest.Client, apitest.ReferencesAccessDatabase, *apitest.ReferencesAccessWorld) *apitest.ReferencesAccessWorld,
) (full, without referencesAccessArm) {
	t.Helper()
	fullDatabase, fullClient := referencesAccessServer(t)
	withoutDatabase, withoutClient := referencesAccessServer(t)
	full = referencesAccessArm{world: seed(t, fullClient, fullDatabase), client: fullClient}
	without = referencesAccessArm{world: seedWithout(t, withoutClient, withoutDatabase, full.world), client: withoutClient}
	apitest.PrepareReferencesAccessScalars(t, full.world, without.world)
	return full, without
}

// referencesAccessServer serves a database over connections that keep the plan of each statement. A
// read sends about 20 statements, and on a seed of a few rows PostgreSQL spends the read's time
// planning them. An answer does not depend on the plan.
func referencesAccessServer(t *testing.T) (apitest.ReferencesAccessDatabase, referencesAccessClient) {
	t.Helper()
	database := storetest.Open(t)
	database = planCacheStore(t, database, "force_generic_plan", 2)
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	return database.Pool, referencesAccessClient{handler: handler}
}

func compareReferencesAccess(t *testing.T, full, without referencesAccessArm, compares func(apitest.ReferencesAccessRead) bool) {
	t.Helper()
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range without.world.Reads() {
		if compares(read) {
			paired[read.Name] = read
		}
	}
	type readPair struct{ full, without apitest.ReferencesAccessRead }
	var pairs []readPair
	for _, read := range full.world.Reads() {
		if !compares(read) {
			continue
		}
		other, ok := paired[read.Name]
		if !ok {
			t.Errorf("%s: the world without the second reader's rows sends no read of that name", read.Name)
			continue
		}
		delete(paired, read.Name)
		pairs = append(pairs, readPair{read, other})
	}
	type answers struct {
		fullStatus, withoutStatus int
		fullAnswer, withoutAnswer []byte
	}
	answered := make([]answers, len(pairs))
	next := make(chan int)
	var readers sync.WaitGroup
	for range referencesAccessConcurrentReads {
		readers.Go(func() {
			for index := range next {
				read, other := pairs[index].full, pairs[index].without
				fullStatus, fullBody := read.Send(t, full.client)
				withoutStatus, withoutBody := other.Send(t, without.client)
				answered[index] = answers{fullStatus, withoutStatus, full.world.Normalize(fullStatus, fullBody), without.world.Normalize(withoutStatus, withoutBody)}
			}
		})
	}
	for index := range pairs {
		next <- index
	}
	close(next)
	readers.Wait()
	differs, firstReaderReads, firstReaderDiffers := map[string]string{}, 0, 0
	for index, pair := range pairs {
		read := pair.full
		fullStatus, withoutStatus := answered[index].fullStatus, answered[index].withoutStatus
		fullAnswer, withoutAnswer := answered[index].fullAnswer, answered[index].withoutAnswer
		for _, answer := range [][]byte{fullAnswer, withoutAnswer} {
			if bytes.Contains(answer, []byte("{UNLABELLED")) {
				t.Errorf("%s: the answer names a value no seed label names: %s", read.Name, answer)
			}
		}
		alike := bytes.Equal(fullAnswer, withoutAnswer)
		switch {
		case read.Login == apitest.ReferencesAccessFirstReader:
			if fullStatus != read.FirstReaderStatus {
				t.Errorf("%s answers the first reader %d on the seed, want %d: %s", read.Name, fullStatus, read.FirstReaderStatus, fullAnswer)
			}
			firstReaderReads++
			if !alike {
				firstReaderDiffers++
			}
			continue
		case read.Login == apitest.ReferencesAccessThirdReader && !read.Backlinks:
			if fullStatus != http.StatusForbidden || withoutStatus != http.StatusForbidden {
				t.Errorf("%s answers %d on the seed and %d without the second reader's rows, want 403 on both", read.Name, fullStatus, withoutStatus)
			}
			continue
		case alike && read.Readable && (fullStatus < 200 || fullStatus > 299):
			t.Errorf("%s reads a node the second reader may read and errs alike on both databases: %s", read.Name, fullAnswer)
		}
		if !alike {
			differs[read.Name] = referencesAccessDifference(fullAnswer, withoutAnswer)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paired)) {
		t.Errorf("%s: the world without the second reader's rows sends a read the full world does not", name)
	}
	for _, name := range slices.Sorted(maps.Keys(differs)) {
		t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read: %s", name, differs[name])
	}
	if firstReaderDiffers == 0 {
		t.Errorf("none of the first reader's %d answers differs between the seed and the seed without the second reader's rows, though she may read the rows left out: the normalizer erases a difference",
			firstReaderReads)
	}
}

func referencesAccessDifference(full, without []byte) string {
	fullStatus, fullBody, _ := bytes.Cut(full, []byte(" "))
	withoutStatus, withoutBody, _ := bytes.Cut(without, []byte(" "))
	if !bytes.Equal(fullStatus, withoutStatus) {
		return fmt.Sprintf("status %s on the seed, %s without", fullStatus, withoutStatus)
	}
	var fullValue, withoutValue any
	if json.Unmarshal(fullBody, &fullValue) != nil || json.Unmarshal(withoutBody, &withoutValue) != nil {
		return "the body"
	}
	return referencesAccessFirstDifference("", fullValue, withoutValue)
}

func referencesAccessFirstDifference(path string, full, without any) string {
	switch full := full.(type) {
	case map[string]any:
		if without, ok := without.(map[string]any); ok {
			keys := slices.Sorted(maps.Keys(full))
			for key := range without {
				if _, held := full[key]; !held {
					keys = append(keys, key)
				}
			}
			for _, key := range keys {
				if difference := referencesAccessFirstDifference(strings.TrimPrefix(path+"."+key, "."), full[key], without[key]); difference != "" {
					return difference
				}
			}
			return ""
		}
	case []any:
		if without, ok := without.([]any); ok {
			if len(full) != len(without) {
				return fmt.Sprintf("%s: %d rows on the seed, %d without", path, len(full), len(without))
			}
			for index := range full {
				if difference := referencesAccessFirstDifference(fmt.Sprintf("%s[%d]", path, index), full[index], without[index]); difference != "" {
					return difference
				}
			}
			return ""
		}
	}
	if reflect.DeepEqual(full, without) {
		return ""
	}
	return fmt.Sprintf("%s: %s on the seed, %s without", path, referencesAccessShort(full), referencesAccessShort(without))
}

func referencesAccessShort(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	if len(encoded) > 100 {
		return string(encoded[:100]) + "…"
	}
	return string(encoded)
}
