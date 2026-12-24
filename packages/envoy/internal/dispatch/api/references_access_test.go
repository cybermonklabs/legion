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
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const referencesAccessExpectedList = "testdata/references_access_expected.tsv"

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
// on the other. Each read that differs must be one testdata/references_access_expected.tsv lists,
// and each read it lists must differ, so the list holds what the change has still to fix. The
// first reader may read every row, so her answers on the two databases differ: the comparison of
// hers must fail, or the normalizer erases a difference.
//
//nolint:paralleltest // the document service of its seeded server settles every room its uploads opened at once on the shared pool when the server shuts down (docs.Service.Shutdown), which held 46 connections in the pod, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	expected := referencesAccessExpected(t)
	compared := referencesAccessComparison{differs: map[string]string{}}
	t.Run("with a private project", func(t *testing.T) {
		full, fullClient := referencesAccessServer(t)
		without, withoutClient := referencesAccessServer(t)
		fullWorld := apitest.SeedReferencesAccess(t, fullClient, full)
		compared.compare(t, fullWorld, apitest.SeedReferencesAccessWithout(t, withoutClient, without, fullWorld), fullClient, withoutClient)
	})
	t.Run("with no private project", func(t *testing.T) {
		full, fullClient := referencesAccessServer(t)
		without, withoutClient := referencesAccessServer(t)
		fullWorld := apitest.SeedReferencesAuthorHalf(t, fullClient, full)
		compared.compare(t, fullWorld, apitest.SeedReferencesAuthorHalfWithout(t, withoutClient, without, fullWorld), fullClient, withoutClient)
	})
	compared.check(t, expected)
}

func referencesAccessServer(t *testing.T) (apitest.ReferencesAccessDatabase, referencesAccessClient) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	return database.Pool, referencesAccessClient{handler: handler}
}

func referencesAccessExpected(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(referencesAccessExpectedList)
	if err != nil {
		t.Fatalf("read the reads that differ: %v", err)
	}
	expected := map[string]string{}
	for index, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if index == 0 {
			if line != "read\tdiffers" {
				t.Fatalf("%s opens with %q, want the header read<TAB>differs", referencesAccessExpectedList, line)
			}
			continue
		}
		read, differs, ok := strings.Cut(line, "\t")
		if !ok || read == "" || differs == "" {
			t.Fatalf("%s:%d is %q, want a read and what differs, tab-separated", referencesAccessExpectedList, index+1, line)
		}
		if _, twice := expected[read]; twice {
			t.Fatalf("%s lists %q twice", referencesAccessExpectedList, read)
		}
		expected[read] = differs
	}
	return expected
}

type referencesAccessComparison struct {
	differs            map[string]string
	firstReaderReads   int
	firstReaderDiffers int
}

func (c *referencesAccessComparison) compare(t *testing.T, full, without *apitest.ReferencesAccessWorld, fullClient, withoutClient apitest.Client) {
	t.Helper()
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range without.Reads() {
		paired[read.Name] = read
	}
	for _, read := range full.Reads() {
		other, ok := paired[read.Name]
		if !ok {
			t.Errorf("%s: the world without the second reader's rows sends no read of that name", read.Name)
			continue
		}
		delete(paired, read.Name)
		fullStatus, fullBody := fullClient.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
		withoutStatus, withoutBody := withoutClient.Do(t, other.Method, other.Path, nil, other.Login, other.Header)
		fullAnswer, withoutAnswer := full.Normalize(fullStatus, fullBody), without.Normalize(withoutStatus, withoutBody)
		for _, answer := range [][]byte{fullAnswer, withoutAnswer} {
			if bytes.Contains(answer, []byte("{UNLABELLED")) {
				t.Errorf("%s: the answer names a value no seed label names: %s", read.Name, answer)
			}
		}
		alike := bytes.Equal(fullAnswer, withoutAnswer)
		switch {
		case read.Login == apitest.ReferencesAccessFirstReader:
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

func (c *referencesAccessComparison) check(t *testing.T, expected map[string]string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(c.differs)) {
		if _, listed := expected[name]; !listed {
			t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read, and %s does not list it: %s",
				name, referencesAccessExpectedList, c.differs[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		if _, differs := c.differs[name]; !differs {
			t.Errorf("%s lists %s, which now answers alike on both databases: take its line off the list", referencesAccessExpectedList, name)
		}
	}
	if c.firstReaderDiffers == 0 {
		t.Errorf("none of the first reader's %d answers differs between the seed and the seed without the second reader's rows, though she may read the rows left out: the normalizer erases a difference",
			c.firstReaderReads)
	}
	if t.Failed() {
		lines := []string{"read\tdiffers"}
		for _, name := range slices.Sorted(maps.Keys(c.differs)) {
			lines = append(lines, name+"\t"+c.differs[name])
		}
		t.Logf("the reads that differ, as %s would list them:\n%s", referencesAccessExpectedList, strings.Join(lines, "\n"))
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
