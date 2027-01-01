package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"google.golang.org/api/option"
)

func indexReadLagEntryReplace(t *testing.T, body []byte, generation, old, replacement string) []byte {
	t.Helper()
	at := bytes.Index(body, []byte(`"generation":`+strconv.Quote(generation)))
	if at < 0 {
		t.Fatalf("index holds no entry for generation %s: %s", generation, body)
	}
	start := bytes.LastIndexByte(body[:at], '{')
	if start < 0 {
		t.Fatalf("entry for generation %s has no opening brace: %s", generation, body)
	}
	offset := bytes.Index(body[start:], []byte(old))
	if offset < 0 {
		t.Fatalf("entry for generation %s holds no %s: %s", generation, old, body)
	}
	at = start + offset
	return slices.Concat(body[:at], []byte(replacement), body[at+len(old):])
}

func indexReadLagFaults() map[string]func(t *testing.T, body []byte) []byte {
	g := strconv.Quote(lagWithdrawalNewest)
	return map[string]func(t *testing.T, body []byte) []byte{
		"entry_decode_failure": func(t *testing.T, body []byte) []byte {
			return indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `"kind":"full"`, `"kind":12`)
		},
		"wrong_repository_id": func(t *testing.T, body []byte) []byte {
			return indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `"repositoryId":`+strconv.Itoa(lagWithdrawalRepositoryID), `"repositoryId":`+strconv.Itoa(lagWithdrawalRepositoryID+1))
		},
		"missing_withdrawn_member": func(t *testing.T, body []byte) []byte {
			return indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `,"withdrawn":false`, ``)
		},
		"null_generation": func(t *testing.T, body []byte) []byte {
			return indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `"generation":`+g, `"generation":null`)
		},
		"unreadable_generation": func(t *testing.T, body []byte) []byte {
			body = indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `"kind":"full"`, `"kind":12`)
			return indexReadLagEntryReplace(t, body, lagWithdrawalNewest, `"generation":`+g, `"generation":12`)
		},
	}
}

func indexReadLagTyped(t *testing.T, region string) string {
	t.Helper()
	return "index-partial: gs://" + lagWithdrawalBuckets[region] + "/" + lagWithdrawalIndexName(t)
}

func indexReadLagOnce(t *testing.T, lines []string, typed string) {
	t.Helper()
	count := 0
	for _, line := range lines {
		switch {
		case line == typed:
			count++
		case strings.Contains(line, "index-partial"):
			t.Errorf("lag line %q is not exactly the typed reason %q", line, typed)
		}
	}
	if count != 1 {
		t.Errorf("lag printed %d lines %q, want exactly 1 for one partly read index object:\n%s", count, typed, strings.Join(lines, "\n"))
	}
}

func indexReadLagFigure(lines []string, region string) string {
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 7 && fields[1] == lagWithdrawalRepo && fields[2] == lagWithdrawalEngine && fields[3] == region {
			return fields[4]
		}
	}
	return ""
}

func indexReadLagSample(t *testing.T, store lagWithdrawalStore, wrap func(http.Handler) http.Handler) ([]string, error) {
	t.Helper()
	objects := httptest.NewServer(wrap(http.HandlerFunc(store.serve)))
	t.Cleanup(objects.Close)
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	pushed := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/widgets":
			fmt.Fprintf(w, `{"id":%d}`, lagWithdrawalRepositoryID)
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/"+strconv.Itoa(lagWithdrawalRepositoryID)+"/activity" &&
			r.URL.Query().Get("ref") == "refs/heads/"+lagWithdrawalBranch:
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s","activity_type":"push","before":%q,"after":%q,"timestamp":%q}]`,
				lagWithdrawalBranch, lagWithdrawalBefore, lagWithdrawalHead, pushed)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	consumer := codegraphbases.Consumer{Buckets: lagWithdrawalBuckets, Objects: codegraphbases.Store{Client: client}}
	var out bytes.Buffer
	err = lagSample(t.Context(), consumer, lag.NewClientForURL("fixture-token", github.URL+"/"), lagWithdrawalRepo, lagWithdrawalEngine, &out)
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"), err
}

// TestIndexReadLagSkippedEntryIsPartial fails if lag prints no typed index-partial
// line, or more than one, for an index read that skipped a malformed entry beside
// entries that parse, or if the other bucket's figure stops counting what parsed.
func TestIndexReadLagSkippedEntryIsPartial(t *testing.T) {
	faults := indexReadLagFaults()
	for _, name := range slices.Sorted(maps.Keys(faults)) {
		t.Run(name, func(t *testing.T) {
			store := newLagWithdrawalStore(t)
			store.index(t, "central", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			key := lagWithdrawalKey{lagWithdrawalBuckets["central"], lagWithdrawalIndexName(t), ""}
			store[key] = faults[name](t, store[key])
			store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			lines, err := store.sample(t)
			indexReadLagOnce(t, lines, indexReadLagTyped(t, "central"))
			if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalNewest {
				t.Errorf("lag in west measured generation %s, want %s (error %v):\n%s", got, lagWithdrawalNewest, err, strings.Join(lines, "\n"))
			}
			if got := indexReadLagFigure(lines, "central"); got == lagWithdrawalNewest {
				t.Errorf("lag in central measured its malformed entry %s:\n%s", got, strings.Join(lines, "\n"))
			}
		})
	}
}

// TestIndexReadLagReadsEachIndexOnce fails if lag reads an index more than once,
// because its withdrawals and its entries can then come from different versions of
// the index and give figures that one read of neither version gives: here the second
// read of central's index withdraws a generation or holds a malformed entry.
func TestIndexReadLagReadsEachIndexOnce(t *testing.T) {
	for _, change := range []string{"withdrawal_list", "entry_withdrawn", "entry_skipped"} {
		t.Run(change, func(t *testing.T) {
			store := newLagWithdrawalStore(t)
			key := lagWithdrawalKey{lagWithdrawalBuckets["central"], lagWithdrawalIndexName(t), ""}
			newer := store.index(t, "central", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			switch change {
			case "withdrawal_list":
				newer.Withdrawn = []string{lagWithdrawalNewest}
			case "entry_withdrawn":
				newer.Entries[1].Withdrawn = true
			}
			second, err := json.Marshal(newer)
			if err != nil {
				t.Fatal(err)
			}
			if change == "entry_skipped" {
				second = indexReadLagEntryReplace(t, second, lagWithdrawalNewest, `"kind":"full"`, `"kind":12`)
			}
			store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			var reads atomic.Int32
			wrap := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					read := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+key.bucket+"/o/") == key.object && r.URL.Query().Get("alt") == "media"
					if read && reads.Add(1) > 1 {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("X-Goog-Generation", "2")
						w.Header().Set("Content-Length", strconv.Itoa(len(second)))
						_, _ = w.Write(second)
						return
					}
					next.ServeHTTP(w, r)
				})
			}
			lines, err := indexReadLagSample(t, store, wrap)
			if n := reads.Load(); n != 1 {
				t.Errorf("lag read central's index %d times, want 1", n)
			}
			typed := indexReadLagTyped(t, "central")
			if change == "entry_skipped" && slices.Contains(lines, typed) {
				indexReadLagOnce(t, lines, typed)
				return
			}
			west, central := indexReadLagFigure(lines, "west"), indexReadLagFigure(lines, "central")
			if west == "" || west != central || slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "index-partial") }) {
				t.Errorf("lag measured west generation %q and central generation %q (error %v), want the one answer of one read of central's index:\n%s", west, central, err, strings.Join(lines, "\n"))
			}
		})
	}
}

// TestIndexReadLagCompleteReadGivesNoReason fails if lag prints a partial or
// unreadable reason after reads in which every entry parsed, or drops a figure.
func TestIndexReadLagCompleteReadGivesNoReason(t *testing.T) {
	t.Run("both_indexes_complete", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		lines, err := store.sample(t)
		if err != nil {
			t.Errorf("lag = %v, want both figures:\n%s", err, strings.Join(lines, "\n"))
		}
		for _, line := range lines {
			if strings.Contains(line, "index-partial") || strings.Contains(line, "index-unreadable") {
				t.Errorf("lag printed the reason %q after complete reads:\n%s", line, strings.Join(lines, "\n"))
			}
		}
		for _, region := range []string{"central", "west"} {
			if got := lagWithdrawalGeneration(t, lines, region); got != lagWithdrawalNewest {
				t.Errorf("lag in %s measured generation %s, want %s:\n%s", region, got, lagWithdrawalNewest, strings.Join(lines, "\n"))
			}
		}
	})
}
