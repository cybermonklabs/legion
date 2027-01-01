package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

const (
	withheldMarker     = "q7xWithheldMarker"
	withheldPath       = "src/private/" + withheldMarker + ".ts"
	withheldCutCause   = "storage: partial request not satisfied"
	withheldRepo       = "github.com/example/widget"
	withheldGeneration = "00000000-0000-4000-8000-000000000001"
	withheldExitHelper = "CODEGRAPH_BASES_WITHHELD_FETCH_EXIT_HELPER"
)

func withheldMemberPair() string {
	return strconv.Quote(withheldPath) + ":1," + strconv.Quote(strings.ToUpper(withheldPath)) + ":2,"
}

func withheldCheck(t *testing.T, surface, text string) {
	t.Helper()
	if strings.Contains(strings.ToLower(text), strings.ToLower(withheldMarker)) {
		t.Errorf("%s holds the planted text %q:\n%s", surface, withheldMarker, text)
	}
}

func withheldReplace(t *testing.T, body []byte, old, replacement string) []byte {
	t.Helper()
	if !bytes.Contains(body, []byte(old)) {
		t.Fatalf("object holds no %s: %s", old, body)
	}
	return bytes.Replace(body, []byte(old), []byte(replacement), 1)
}

type withheldCommand struct {
	fake      *commandStorage
	hash      string
	indexName string
	seed      []string
	list      string
}

func newWithheldCommand(t *testing.T, editManifest func([]byte) []byte) withheldCommand {
	t.Helper()
	engine := json.RawMessage(`{"cli":"1.6.7","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":1000,"CODEGRAPH_VALUE_REFS":true}}`)
	hash, err := codegraphbases.ManifestEngineHash(engine)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := json.MarshalIndent(codegraphbases.Manifest{Repo: withheldRepo, RepositoryID: 123456789, Generation: withheldGeneration, Engine: engine,
		Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if editManifest != nil {
		manifest = editManifest(manifest)
	}
	engineStore := t.TempDir()
	sealed := filepath.Join(engineStore, withheldRepo, "bases", withheldGeneration)
	if err := os.MkdirAll(sealed, 0700); err != nil {
		t.Fatal(err)
	}
	row, err := json.Marshal(codegraphbases.Engine{Hash: hash, Release: "v1.6.7-fork.1", Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	rowFile, list := filepath.Join(engineStore, "engine-row.json"), filepath.Join(engineStore, "sources.json")
	for path, body := range map[string][]byte{
		filepath.Join(sealed, "manifest.json"): append(manifest, '\n'),
		filepath.Join(sealed, "codegraph.db"):  []byte("fixture database bytes"),
		rowFile:                                append(row, '\n'),
		list:                                   []byte(`{"revision":2,"sources":[{"repo":"` + withheldRepo + `","repositoryId":123456789,"defaultBranch":"main"}],"test":true}`),
	} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return withheldCommand{
		fake: newCommandStorage(t), hash: hash, list: list,
		indexName: "v1/" + withheldRepo + "/repositories/123456789/engines/" + hash + "/index.json",
		seed:      []string{"--repo", withheldRepo, "--engine-store", engineStore, "--generation", withheldGeneration, "--engine-row", rowFile},
	}
}

func (c withheldCommand) run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	var out, diag bytes.Buffer
	err := run(t.Context(), fixtureCommandArgs(name, args...), &out, &diag)
	return out.String() + diag.String(), err
}

func (c withheldCommand) publish(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{c.seed, {"--list", c.list}} {
		if out, err := c.run(t, "publish", args...); err != nil {
			t.Fatalf("publish %v: %v\n%s", args, err, out)
		}
	}
}

func (c withheldCommand) plant(t *testing.T, edit func(*testing.T, []byte) []byte) {
	t.Helper()
	c.fake.mu.Lock()
	defer c.fake.mu.Unlock()
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		object := c.fake.objects[bucket+"/"+c.indexName]
		object.body = edit(t, object.body)
		c.fake.objects[bucket+"/"+c.indexName] = object
	}
}

func (c withheldCommand) fetchArgs(root string) []string {
	return []string{"--repo", withheldRepo, "--engine", c.hash, "--generation", withheldGeneration, "--store", root}
}

func withheldIndexEdits() map[string]func(*testing.T, []byte) []byte {
	return map[string]func(*testing.T, []byte) []byte{
		"index_member_pair": func(t *testing.T, body []byte) []byte {
			return withheldReplace(t, body, `"entries":`, withheldMemberPair()+`"entries":`)
		},
		"published_at": func(t *testing.T, body []byte) []byte {
			return withheldReplace(t, body, `"publishedAt":"`, `"publishedAt":"`+withheldPath+`","publishedAtText":"`)
		},
		"entry_object": func(t *testing.T, body []byte) []byte {
			return withheldReplace(t, body, `"object":"`, `"object":"`+withheldPath+`","objectText":"`)
		},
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

// TestOutputWithholdingLag fails if lag prints, or returns, text decoded from central's
// index: a time value, an object name or an engine hash planted with a private path.
func TestOutputWithholdingLag(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"published_at", `"publishedAt":"`, `"publishedAt":"` + withheldPath + `","publishedAtText":"`},
		{"entry_object", `"object":"`, `"object":"` + withheldPath + `","objectText":"`},
		{"engine_hash", `"hash":"` + lagWithdrawalEngine + `"`, `"hash":"` + withheldPath + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newLagWithdrawalStore(t)
			store.index(t, "central", nil, lagWithdrawalNewest)
			store.replace(t, "central", tc.old, tc.replacement)
			store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
			lines, err := store.sample(t)
			if err == nil {
				t.Errorf("lag passed with a malformed index in central:\n%s", strings.Join(lines, "\n"))
			}
			withheldCheck(t, "lag's stdout", strings.Join(lines, "\n"))
			if err != nil {
				withheldCheck(t, "lag's error", err.Error())
			}
		})
	}
}

// TestOutputWithholdingLagOneLine fails if the cause of a read of central's index that broke
// off, and whose resumed read failed, splits lag's line for central over two lines, or if
// that line or lag's error prints the cause twice.
func TestOutputWithholdingLagOneLine(t *testing.T) {
	t.Run("cut_read", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		key := lagWithdrawalKey{lagWithdrawalBuckets["central"], lagWithdrawalIndexName(t), ""}
		body := store[key]
		lines, err := indexReadLagSample(t, store, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+key.bucket+"/o/") != key.object || r.URL.Query().Get("alt") != "media" {
					next.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Goog-Generation", "1")
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				_, _ = w.Write(body[:len(body)/2])
				_ = http.NewResponseController(w).Flush()
			})
		})
		if err == nil {
			t.Errorf("lag passed although the read of central's index broke off:\n%s", strings.Join(lines, "\n"))
		}
		all := slices.Clone(lines)
		if err != nil {
			all = append(all, strings.Split(err.Error(), "\n")...)
		}
		for _, line := range all {
			if strings.HasPrefix(line, withheldCutCause) {
				t.Errorf("lag's cause continues on a line of its own (%q), so one record spans two lines:\n%s", withheldCutCause, strings.Join(all, "\n"))
			}
			if n := strings.Count(line, withheldCutCause); n > 1 {
				t.Errorf("a line of lag holds the cause %q %d times, want once:\n%s", withheldCutCause, n, line)
			}
		}
	})
}

// TestOutputWithholdingFetchCommand fails if fetch --test prints, or returns, text decoded
// from the test buckets' index.
func TestOutputWithholdingFetchCommand(t *testing.T) {
	edits := withheldIndexEdits()
	for _, name := range []string{"index_member_pair", "entry_object"} {
		t.Run(name, func(t *testing.T) {
			c := newWithheldCommand(t, nil)
			c.publish(t)
			c.plant(t, edits[name])
			out, err := c.run(t, "fetch", c.fetchArgs(t.TempDir())...)
			if err == nil {
				t.Errorf("fetch passed with a malformed index:\n%s", out)
			}
			withheldCheck(t, "fetch's output", out)
			if err != nil {
				withheldCheck(t, "fetch's error", err.Error())
			}
		})
	}
}

// TestOutputWithholdingPublishCommand fails if publish --test, publishing a sealed generation
// or withdrawing one, prints or returns text decoded from the test buckets' index or from
// the sealed manifest.
func TestOutputWithholdingPublishCommand(t *testing.T) {
	t.Run("engine_store/published_at", func(t *testing.T) {
		c := newWithheldCommand(t, nil)
		c.publish(t)
		c.plant(t, withheldIndexEdits()["published_at"])
		out, err := c.run(t, "publish", c.seed...)
		if err == nil {
			t.Errorf("publish passed with a malformed index:\n%s", out)
		}
		withheldCheck(t, "publish's output", out)
		if err != nil {
			withheldCheck(t, "publish's error", err.Error())
		}
	})
	t.Run("withdraw/published_at", func(t *testing.T) {
		c := newWithheldCommand(t, nil)
		c.publish(t)
		c.plant(t, withheldIndexEdits()["published_at"])
		out, err := c.run(t, "publish", "--repo", withheldRepo, "--engine", c.hash, "--withdraw", withheldGeneration)
		if err == nil {
			t.Errorf("publish --withdraw passed with a malformed index:\n%s", out)
		}
		withheldCheck(t, "publish --withdraw's output", out)
		if err != nil {
			withheldCheck(t, "publish --withdraw's error", err.Error())
		}
	})
	t.Run("sealed_manifest/manifest_member_pair", func(t *testing.T) {
		c := newWithheldCommand(t, func(body []byte) []byte {
			open := bytes.IndexByte(body, '{')
			return slices.Concat(body[:open+1], []byte(withheldMemberPair()), body[open+1:])
		})
		out, err := c.run(t, "publish", c.seed...)
		if err == nil {
			t.Errorf("publish passed with a malformed sealed manifest:\n%s", out)
		}
		withheldCheck(t, "publish's output", out)
		if err != nil {
			withheldCheck(t, "publish's error", err.Error())
		}
	})
}

// TestOutputWithholdingFetchExit fails if fetch --test of a withdrawn generation does not
// exit with base-missing's code 3, which needs fetch's error to keep ErrBaseMissing.
func TestOutputWithholdingFetchExit(t *testing.T) {
	t.Run("withdrawn_generation", func(t *testing.T) {
		c := newWithheldCommand(t, nil)
		c.publish(t)
		if out, err := c.run(t, "publish", "--repo", withheldRepo, "--engine", c.hash, "--withdraw", withheldGeneration); err != nil {
			t.Fatalf("withdraw: %v\n%s", err, out)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		args, err := json.Marshal(fixtureCommandArgs("fetch", c.fetchArgs(t.TempDir())...))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(executable, "-test.run=^TestOutputWithholdingFetchExitCLIProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), withheldExitHelper+"="+string(args))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err = cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Errorf("fetch of a withdrawn generation exited with %v, want exit code 3 (base-missing)\nstderr: %s", err, &stderr)
		}
	})
}

func TestOutputWithholdingFetchExitCLIProcess(t *testing.T) {
	encoded := os.Getenv(withheldExitHelper)
	if encoded == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(encoded), &args); err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"codegraph-bases"}, args...)
	main()
	os.Exit(0)
}
