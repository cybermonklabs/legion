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
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
// c-access. Two servers, each on a database of its own, take c-access's seed and the same seed
// without the rows the second reader may not read, and each is sent its own world's reads, paired
// by name: the whole read and the backlinks read of each node the run names, as each reader. Each
// answer of the second reader, and each backlinks answer of the third, normalized by its world,
// must be the same on both databases; the third reader's whole read answers 403 on both; and a
// read of a node the second reader may read must not err alike on both. A second pair, with no
// private project, holds the reserved lens and its finding on one database and the finding alone
// on the other. The first reader may read every row, so her answers on the two databases differ:
// the comparison of hers must fail, or the normalizer erases a difference.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	compared := referencesAccessComparison{differs: map[string]string{}}
	t.Run("with a private project", func(t *testing.T) {
		full, fullClient := referencesAccessServer(t)
		without, withoutClient := referencesAccessServer(t)
		fullWorld := apitest.SeedReferencesAccess(t, fullClient, full)
		compared.compare(t, fullWorld, apitest.SeedReferencesAccessWithout(t, withoutClient, without, fullWorld), fullClient, withoutClient)
		referencesAccessTimestampSwap(t, fullWorld, fullClient)
	})
	t.Run("with no private project", func(t *testing.T) {
		full, fullClient := referencesAccessServer(t)
		without, withoutClient := referencesAccessServer(t)
		fullWorld := apitest.SeedReferencesAuthorHalf(t, fullClient, full)
		compared.compare(t, fullWorld, apitest.SeedReferencesAuthorHalfWithout(t, withoutClient, without, fullWorld), fullClient, withoutClient)
	})
	compared.check(t)
}

//nolint:paralleltest // two seeded servers settle the rooms their uploads opened on the shared pool at shutdown, as the test above does
func TestAnAnchoredReferencesNodeKeepsItsScopeWithinTheReadersAccess(t *testing.T) {
	full, fullClient := referencesAccessServer(t)
	without, withoutClient := referencesAccessServer(t)
	fullWorld := apitest.SeedReferencesAccess(t, fullClient, full)
	withoutWorld := apitest.SeedReferencesAccessWithout(t, withoutClient, without, fullWorld)
	var readableScope string
	if err := full.QueryRow(t.Context(), `select id::text from artifacts where name = 'moved-three.md'`).Scan(&readableScope); err != nil {
		t.Fatalf("read the seeded moved document: %v", err)
	}
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range withoutWorld.Reads() {
		paired[read.Name] = read
	}
	type observed struct {
		read                      apitest.ReferencesAccessRead
		fullStatus, withoutStatus int
		fullBody, withoutBody     []byte
	}
	var answers []observed
	for _, read := range fullWorld.Reads() {
		if !strings.Contains(read.Name, "=anchored comment as ") || read.Login == apitest.ReferencesAccessThirdReader {
			continue
		}
		other, found := paired[read.Name]
		if !found {
			t.Fatalf("the other world holds no read of %s", read.Name)
		}
		status, body := fullClient.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
		otherStatus, otherBody := withoutClient.Do(t, other.Method, other.Path, nil, other.Login, other.Header)
		t.Logf("%s: full status=%d body=%s; without status=%d body=%s", read.Name, status, body, otherStatus, otherBody)
		if status != http.StatusOK || otherStatus != http.StatusOK {
			t.Fatalf("%s: statuses %d and %d, want 200", read.Name, status, otherStatus)
		}
		var answer struct {
			Node struct {
				Scope *string `json:"question_document"`
			} `json:"node"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		if read.Login == apitest.ReferencesAccessFirstReader && (answer.Node.Scope == nil || *answer.Node.Scope != readableScope) {
			t.Errorf("%s names scope %v, want the seeded document %s", read.Name, answer.Node.Scope, readableScope)
		}
		answers = append(answers, observed{read, status, otherStatus, body, otherBody})
		query, err := url.Parse(read.Path)
		if err != nil {
			t.Fatal(err)
		}
		address := query.Query().Get("to")
		if address == "" {
			continue
		}
		namesPath := strings.Replace(query.Path, "/references", "/reference-targets", 1) + "?ref=" + url.QueryEscape(address)
		namesStatus, names := fullClient.Do(t, http.MethodGet, namesPath, nil, read.Login, read.Header)
		if namesStatus != http.StatusOK || bytes.Contains(names, []byte(`"question_document"`)) {
			t.Errorf("%s: names-only read answers %d %s, want 200 without source scopes", read.Name, namesStatus, names)
		}
	}
	if len(answers) == 0 {
		t.Fatal("the existing access seed holds no anchored-comment read")
	}
	apitest.PrepareReferencesAccessScalars(t, fullWorld, withoutWorld)
	for _, answer := range answers {
		if answer.read.Login != apitest.ReferencesAccessSecondReader {
			continue
		}
		full := fullWorld.Normalize(answer.fullStatus, answer.fullBody)
		without := withoutWorld.Normalize(answer.withoutStatus, answer.withoutBody)
		if bytes.Contains(full, []byte("{UNLABELLED")) || bytes.Contains(without, []byte("{UNLABELLED")) {
			t.Errorf("%s has an uninventoried scalar: full=%s without=%s", answer.read.Name, full, without)
		}
		if !bytes.Equal(full, without) {
			t.Errorf("%s differs with the inaccessible document present: %s", answer.read.Name, referencesAccessDifference(full, without))
		}
	}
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

func referencesAccessServer(t *testing.T) (apitest.ReferencesAccessDatabase, referencesAccessClient) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	return database.Pool, referencesAccessClient{handler: handler}
}

type referencesAccessComparison struct {
	differs            map[string]string
	firstReaderReads   int
	firstReaderDiffers int
}

func (c *referencesAccessComparison) compare(t *testing.T, full, without *apitest.ReferencesAccessWorld, fullClient, withoutClient apitest.Client) {
	t.Helper()
	apitest.PrepareReferencesAccessScalars(t, full, without)
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range without.Reads() {
		paired[read.Name] = read
	}
	type readPair struct{ full, without apitest.ReferencesAccessRead }
	var pairs []readPair
	for _, read := range full.Reads() {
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
				fullStatus, fullBody := fullClient.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
				withoutStatus, withoutBody := withoutClient.Do(t, other.Method, other.Path, nil, other.Login, other.Header)
				answered[index] = answers{fullStatus, withoutStatus, full.Normalize(fullStatus, fullBody), without.Normalize(withoutStatus, withoutBody)}
			}
		})
	}
	for index := range pairs {
		next <- index
	}
	close(next)
	readers.Wait()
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
			c.firstReaderReads++
			if !alike {
				c.firstReaderDiffers++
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
			c.differs[read.Name] = referencesAccessDifference(fullAnswer, withoutAnswer)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paired)) {
		t.Errorf("%s: the world without the second reader's rows sends a read the full world does not", name)
	}
}

func (c *referencesAccessComparison) check(t *testing.T) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(c.differs)) {
		t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read: %s", name, c.differs[name])
	}
	if c.firstReaderDiffers == 0 {
		t.Errorf("none of the first reader's %d answers differs between the seed and the seed without the second reader's rows, though she may read the rows left out: the normalizer erases a difference",
			c.firstReaderReads)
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
