package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"google.golang.org/api/option"
)

const (
	lagWithdrawalRepo         = "github.com/example/widgets"
	lagWithdrawalRepositoryID = 101
	lagWithdrawalEngine       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	lagWithdrawalHead         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	lagWithdrawalBefore       = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	lagWithdrawalBranch       = "main"
	lagWithdrawalOlder        = "d2084eda-0f41-4e56-8a59-4f929336ff49"
	lagWithdrawalNewest       = "94cdec18-faca-40eb-93d7-62db9a23f52e"
	lagWithdrawalOther        = "5b1c3e8a-7d2f-4c6b-9e1a-2f3d4c5b6a71"
)

var lagWithdrawalBuckets = codegraphbases.BucketPair{"central": "example-bases-central", "west": "example-bases-west"}

type lagWithdrawalKey struct{ bucket, object, generation string }

type lagWithdrawalStore map[lagWithdrawalKey][]byte

func (s lagWithdrawalStore) put(t *testing.T, key lagWithdrawalKey, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	s[key] = body
}

func lagWithdrawalIndexName(t *testing.T) string {
	t.Helper()
	name, err := codegraphbases.IndexObjectName(lagWithdrawalRepo, lagWithdrawalRepositoryID, lagWithdrawalEngine)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func (s lagWithdrawalStore) index(t *testing.T, region string, withdrawn []string, generations ...string) codegraphbases.Index {
	t.Helper()
	bucket := lagWithdrawalBuckets[region]
	entries := make([]codegraphbases.Entry, 0, len(generations))
	for i, generation := range generations {
		prefix, err := codegraphbases.GenerationPrefix(lagWithdrawalRepo, lagWithdrawalRepositoryID, lagWithdrawalEngine, generation)
		if err != nil {
			t.Fatal(err)
		}
		manifest := codegraphbases.ObjectRef{Object: prefix + "manifest.json", ObjectGeneration: 20, Size: 101, SHA256: lagWithdrawalEngine}
		database := codegraphbases.ObjectRef{Object: prefix + "codegraph.db.zst", ObjectGeneration: 21, Size: 102, SHA256: lagWithdrawalEngine}
		for _, ref := range []codegraphbases.ObjectRef{manifest, database} {
			version := strconv.FormatInt(ref.ObjectGeneration, 10)
			s.put(t, lagWithdrawalKey{bucket, ref.Object, version}, map[string]string{
				"bucket": bucket, "name": ref.Object, "generation": version, "size": strconv.FormatInt(ref.Size, 10),
			})
		}
		created := time.Now().UTC().Add(-time.Minute + time.Duration(i)*time.Second)
		entries = append(entries, codegraphbases.Entry{
			RepositoryID: lagWithdrawalRepositoryID, Generation: generation, Commit: lagWithdrawalHead, Tree: lagWithdrawalBefore,
			Created: created, PublishedAt: created, Run: "example-run", RunSequence: int64(i + 1), Kind: "full",
			Manifest: manifest, Database: database, Raw: codegraphbases.Digest{Size: 105, SHA256: lagWithdrawalEngine},
		})
	}
	index := codegraphbases.Index{
		Engine:  codegraphbases.Engine{Hash: lagWithdrawalEngine, Release: "v1.0.0", Settings: map[string]string{}},
		Entries: entries, Withdrawn: append([]string{}, withdrawn...), Retired: []codegraphbases.RetiredEntry{},
	}
	s.put(t, lagWithdrawalKey{bucket, lagWithdrawalIndexName(t), ""}, index)
	return index
}

func (s lagWithdrawalStore) replace(t *testing.T, region, old, replacement string) {
	t.Helper()
	key := lagWithdrawalKey{lagWithdrawalBuckets[region], lagWithdrawalIndexName(t), ""}
	if !bytes.Contains(s[key], []byte(old)) {
		t.Fatalf("fixture index in %s does not hold %s: %s", region, old, s[key])
	}
	s[key] = bytes.Replace(s[key], []byte(old), []byte(replacement), 1)
}

func (s lagWithdrawalStore) serve(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/storage/v1/b/")
	bucket, object, split := strings.Cut(path, "/o/")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet || !ok || !split {
		http.Error(w, `{"error":{"code":400,"message":"unexpected storage route"}}`, http.StatusBadRequest)
		return
	}
	data, found := s[lagWithdrawalKey{bucket, object, r.URL.Query().Get("generation")}]
	media := r.URL.Query().Get("alt") == "media"
	isJSON := object == codegraphbases.SourcesObjectName || strings.HasSuffix(object, "/index.json")
	switch {
	case !found:
		http.Error(w, `{"error":{"code":404,"message":"storage object not found"}}`, http.StatusNotFound)
	case isJSON && !media:
		fmt.Fprintf(w, `{"bucket":%q,"name":%q,"generation":"1","size":"%d"}`, bucket, object, len(data))
	case !isJSON && media:
		http.Error(w, `{"error":{"code":400,"message":"lag must read metadata"}}`, http.StatusBadRequest)
	default:
		w.Header().Set("X-Goog-Generation", "1")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	}
}

func newLagWithdrawalStore(t *testing.T) lagWithdrawalStore {
	t.Helper()
	store := make(lagWithdrawalStore)
	for _, bucket := range lagWithdrawalBuckets {
		store.put(t, lagWithdrawalKey{bucket, codegraphbases.SourcesObjectName, ""}, codegraphbases.Sources{
			Revision: 1,
			Sources:  []codegraphbases.Source{{RepositoryID: lagWithdrawalRepositoryID, Repo: lagWithdrawalRepo, DefaultBranch: lagWithdrawalBranch}},
		})
	}
	return store
}

func (s lagWithdrawalStore) sample(t *testing.T) ([]string, error) {
	t.Helper()
	objects := httptest.NewServer(http.HandlerFunc(s.serve))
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
	err = lagSample(t.Context(), consumer, lag.NewClientForURL("", github.URL+"/"), lagWithdrawalRepo, lagWithdrawalEngine, &out)
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"), err
}

func lagWithdrawalGeneration(t *testing.T, lines []string, region string) string {
	t.Helper()
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 7 && fields[1] == lagWithdrawalRepo && fields[2] == lagWithdrawalEngine && fields[3] == region {
			return fields[4]
		}
	}
	t.Errorf("no lag figure for %s in:\n%s", region, strings.Join(lines, "\n"))
	return ""
}

// TestLagHonoursWithdrawalFromEveryIndex fails if lag finds a bucket's newest
// usable base by that bucket's own index alone, because west then reports the
// generation that central's index withdraws and that no consumer selects.
func TestLagHonoursWithdrawalFromEveryIndex(t *testing.T) {
	t.Run("central_withdraws_west_newest", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", []string{lagWithdrawalNewest}, lagWithdrawalOlder)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		lines, err := store.sample(t)
		if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalOlder {
			t.Errorf("lag in west measured generation %s, want %s because central withdraws %s (error %v):\n%s",
				got, lagWithdrawalOlder, lagWithdrawalNewest, err, strings.Join(lines, "\n"))
		}
		if got := lagWithdrawalGeneration(t, lines, "central"); got != lagWithdrawalOlder {
			t.Errorf("lag in central measured generation %s, want %s:\n%s", got, lagWithdrawalOlder, strings.Join(lines, "\n"))
		}
	})
}

// TestLagReportsPartlyReadIndex fails if lag prints no typed line, or more than
// that text, for an index it read only partly, or if its figure drops the
// withdrawal that parsed in that index.
func TestLagReportsPartlyReadIndex(t *testing.T) {
	for _, kind := range []string{"decode_failure", "invalid_retirement", "skipped_entry"} {
		t.Run(kind, func(t *testing.T) {
			store := newLagWithdrawalStore(t)
			generations := []string{lagWithdrawalOlder}
			if kind == "skipped_entry" {
				generations = append(generations, lagWithdrawalOther)
			}
			central := store.index(t, "central", []string{lagWithdrawalNewest}, generations...)
			switch kind {
			case "decode_failure":
				store.replace(t, "central", `"release":"v1.0.0"`, `"release":12`)
			case "invalid_retirement":
				central.Retired = []codegraphbases.RetiredEntry{{Generation: lagWithdrawalOther, RunSequence: 0, LeftAt: time.Now().UTC()}}
				store.put(t, lagWithdrawalKey{lagWithdrawalBuckets["central"], lagWithdrawalIndexName(t), ""}, central)
			case "skipped_entry":
				store.replace(t, "central", `"generation":"`+lagWithdrawalOther+`"`, `"generation":null`)
			}
			store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			lines, err := store.sample(t)
			typed := "index-partial: gs://" + lagWithdrawalBuckets["central"] + "/" + lagWithdrawalIndexName(t)
			count := 0
			for _, line := range lines {
				if line == typed {
					count++
				} else if strings.Contains(line, "index-partial") {
					t.Errorf("lag line %q is not exactly the typed reason %q", line, typed)
				}
			}
			if count != 1 {
				t.Errorf("lag printed %d lines %q, want 1 (error %v):\n%s", count, typed, err, strings.Join(lines, "\n"))
			}
			if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalOlder {
				t.Errorf("lag in west measured generation %s, want %s because central's partly read index withdraws %s:\n%s",
					got, lagWithdrawalOlder, lagWithdrawalNewest, strings.Join(lines, "\n"))
			}
		})
	}
}

// TestLagWithholdsIndexText fails if lag prints on stdout, or returns in the error that main
// prints on stderr, text that the store copies from an index it read only partly (ruling 145):
// here a planted private path and line in two member names that differ only in case, at the top
// of central's index or in one of its entries. Lag must still print the typed line for that
// index, a line for central, an error that names central, and west's figure without the
// generation that central withdraws.
func TestLagWithholdsIndexText(t *testing.T) {
	const plantedPath = "src/private/lag-handler.ts"
	const plantedLine = "codegraph: parsed 3 symbols in " + plantedPath
	planted := strconv.Quote(plantedLine) + ":1," + strconv.Quote(strings.ToUpper(plantedLine[:1])+plantedLine[1:]) + ":2,"
	other := `"generation":"` + lagWithdrawalOther + `"`
	for _, kind := range []string{"index_members", "entry_members"} {
		t.Run(kind, func(t *testing.T) {
			store := newLagWithdrawalStore(t)
			store.index(t, "central", []string{lagWithdrawalNewest}, lagWithdrawalOlder, lagWithdrawalOther)
			switch kind {
			case "index_members":
				store.replace(t, "central", `"entries":`, planted+`"entries":`)
			case "entry_members":
				store.replace(t, "central", other, planted+other)
			}
			store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			lines, err := store.sample(t)
			typed := "index-partial: gs://" + lagWithdrawalBuckets["central"] + "/" + lagWithdrawalIndexName(t)
			if !slices.Contains(lines, typed) {
				t.Errorf("lag printed no line %q:\n%s", typed, strings.Join(lines, "\n"))
			}
			if !slices.ContainsFunc(lines, func(line string) bool {
				fields := strings.Fields(line)
				return len(fields) > 3 && fields[3] == "central"
			}) {
				t.Errorf("lag printed no line for central:\n%s", strings.Join(lines, "\n"))
			}
			if err == nil || !strings.Contains(err.Error(), "central") {
				t.Errorf("lag error = %v, want a failure that names central", err)
			}
			if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalOlder {
				t.Errorf("lag in west measured generation %s, want %s because central's partly read index withdraws %s:\n%s",
					got, lagWithdrawalOlder, lagWithdrawalNewest, strings.Join(lines, "\n"))
			}
			outputs := map[string]string{"lag's stdout": strings.Join(lines, "\n")}
			if err != nil {
				outputs["lag's error"] = err.Error()
			}
			for name, text := range outputs {
				for _, private := range []string{plantedPath, plantedLine} {
					if strings.Contains(text, private) {
						t.Errorf("%s holds the planted text %q:\n%s", name, private, text)
					}
				}
			}
		})
	}
}

// TestLagHonoursOnlyParsedWithdrawals fails if lag skips a generation that no parsed
// withdrawal lists (for example every generation another index lists, or an element
// of a withdrawal list that does not parse on its own), or if it prints a partial-read
// line after complete reads.
func TestLagHonoursOnlyParsedWithdrawals(t *testing.T) {
	t.Run("other_generation_withdrawn", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", []string{lagWithdrawalOther}, lagWithdrawalNewest)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		lines, err := store.sample(t)
		if err != nil {
			t.Errorf("lag = %v, want both figures:\n%s", err, strings.Join(lines, "\n"))
		}
		for _, region := range []string{"central", "west"} {
			if got := lagWithdrawalGeneration(t, lines, region); got != lagWithdrawalNewest {
				t.Errorf("lag in %s measured generation %s, want %s:\n%s", region, got, lagWithdrawalNewest, strings.Join(lines, "\n"))
			}
		}
		if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "index-partial") }) {
			t.Errorf("lag reported a partial read after complete reads:\n%s", strings.Join(lines, "\n"))
		}
	})
	t.Run("withdrawn_element_not_a_string", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", nil, lagWithdrawalOlder)
		g := strconv.Quote(lagWithdrawalNewest)
		store.replace(t, "central", `"withdrawn":[]`, `"withdrawn":[12345,{"generation":`+g+`},[`+g+`],null]`)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		lines, _ := store.sample(t)
		if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalNewest {
			t.Errorf("lag in west measured generation %s, want %s because no withdrawal element parsed:\n%s", got, lagWithdrawalNewest, strings.Join(lines, "\n"))
		}
	})
}
