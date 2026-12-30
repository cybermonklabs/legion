package codegraphbases

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type sharedOriginCase struct {
	Name           string   `json:"name"`
	URLs           []string `json:"urls"`
	ListedRepo     string   `json:"listedRepo"`
	AlsoListedRepo string   `json:"alsoListedRepo"`
	Sources        []string `json:"sources"`
	EffectiveURL   string   `json:"effectiveUrl"`
	Rewrite        []string `json:"rewrite"`
	Standalone     bool     `json:"standalone"`
}

func TestPrepareSharedOriginTable(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "shared-origin-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int                `json:"version"`
		Cases   []sharedOriginCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("unexpected shared origin fixture version %d or case count %d", fixture.Version, len(fixture.Cases))
	}
	names := make(map[string]bool, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		if tc.Name == "" || names[tc.Name] {
			t.Fatalf("missing or duplicate case name %q", tc.Name)
		}
		names[tc.Name] = true
		t.Run(tc.Name, func(t *testing.T) {
			assertPrepareSharedOrigin(t, tc)
		})
	}
}

func assertPrepareSharedOrigin(t *testing.T, tc sharedOriginCase) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	checkout, revision := prepareContractCheckout(t)
	fake, objects := newObjectTestStore(t)
	engine := prepareContractIdentity(1000)
	consumer := prepareLateAbsenceConsumer(t, fake, objects, checkout, engine)
	prepareContractGit(t, checkout, "remote", "remove", "origin")
	for _, origin := range tc.URLs {
		prepareContractGit(t, checkout, "config", "--add", "remote.origin.url", origin)
	}
	if len(tc.Rewrite) > 0 {
		if len(tc.Rewrite) != 2 || !strings.HasPrefix(tc.Rewrite[0], "url.") {
			t.Fatalf("invalid Git rewrite fixture: %v", tc.Rewrite)
		}
		prepareContractGit(t, checkout, "config", tc.Rewrite[0], tc.Rewrite[1])
	}
	if tc.EffectiveURL != "" {
		got := prepareContractGit(t, checkout, "remote", "get-url", "origin")
		if got != tc.EffectiveURL {
			t.Fatalf("Git resolved origin to %q, want %q", got, tc.EffectiveURL)
		}
	}
	listed := tc.Sources
	if listed == nil {
		if tc.AlsoListedRepo != "" {
			listed = append(listed, tc.AlsoListedRepo)
		}
		listed = append(listed, tc.ListedRepo)
	}
	sources := make([]Source, 0, len(listed))
	var wantIndex string
	var wantBase objectTestGenerationFixture
	for i, repo := range listed {
		source := Source{Repo: repo, RepositoryID: int64(123456789 + i), DefaultBranch: "main"}
		sources = append(sources, source)
		base := seedPrepareRepositoryBase(t, fake, engine, source, int64(i+1), revision, []byte("shared origin fixture for "+repo))
		indexName := fmt.Sprintf("v1/%s/repositories/%d/engines/%s/index.json", repo, source.RepositoryID, engine.index.Hash)
		fake.putJSON(indexName, Index{
			Engine: engine.index, Entries: []Entry{base.entry}, Withdrawn: []string{}, Retired: []RetiredEntry{},
		})
		if repo == tc.ListedRepo {
			wantIndex, wantBase = indexName, base
		}
	}
	if !tc.Standalone && wantIndex == "" {
		t.Fatalf("expected selected repository %q is absent from %v", tc.ListedRepo, listed)
	}
	fake.putJSON(SourcesObjectName, Sources{Revision: 2, Sources: sources})
	result, err := consumer.Prepare(t.Context(), checkout)
	if !consumerAuditReadMedia(fake, SourcesObjectName) {
		t.Fatal("Prepare did not read the fixture source list")
	}
	var indexReads []string
	for _, req := range fake.history() {
		if req.kind == "media" && strings.HasSuffix(req.name, "/index.json") {
			indexReads = append(indexReads, req.name)
		}
	}
	if tc.Standalone {
		if !errors.Is(err, ErrUnlisted) || result.Generation != "" || len(indexReads) != 0 {
			t.Fatalf("Prepare used an unlisted origin: result=%+v err=%v index reads=%v", result, err, indexReads)
		}
		return
	}
	store := filepath.Join(consumer.Root, engine.index.Hash)
	generation := wantBase.entry.Generation
	if err != nil || result.Generation != generation || result.Store != store ||
		result.DownloadedBytes != wantBase.entry.Database.Size || len(indexReads) == 0 {
		t.Fatalf("Prepare did not select generation %s for listed repository %q: result=%+v err=%v index reads=%v", generation, tc.ListedRepo, result, err, indexReads)
	}
	for _, name := range indexReads {
		if name != wantIndex {
			t.Fatalf("Prepare read %q, want selected source key %q", name, wantIndex)
		}
	}
	repoDir := filepath.Join(store, tc.ListedRepo)
	baseDir := filepath.Join(repoDir, "bases", generation)
	if info, err := os.Lstat(baseDir); err != nil || !info.IsDir() {
		t.Fatalf("Prepare did not install generation at listed path %s: %v", baseDir, err)
	}
	assertPrepareContractBase(t, baseDir, wantBase)
	assertPrepareContractRegistration(t, repoDir, checkout, wantBase)
	live, err := checkoutRegistrations(repoDir, engine.index.Hash)
	if err != nil || !live[generation] {
		t.Fatalf("checkout %s has no live registration for generation %s at %s: %v", checkout, generation, repoDir, err)
	}
}
