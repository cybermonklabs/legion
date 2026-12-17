package ghairlock_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghairlock"
)

func versions(t *testing.T, mirror string) []string {
	t.Helper()
	entries, err := os.ReadDir(mirror)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "v") {
			names = append(names, entry.Name())
		}
	}
	return names
}

// A version reads back whole: each owner's release with the version's authority, the owners it
// holds, and a grant with no end as one with no end.
func TestAVersionReadsBackWhole(t *testing.T) {
	t.Parallel()
	mirror := filepath.Join(t.TempDir(), "gh-airlock")
	ends := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	acme := ghairlock.Release{Owner: "acme", Profile: "GITHUB_WRITE", Targets: []string{"acme/widget"}, Placeholder: "airlock-placeholder-acme",
		ProxyURL: "http://agent-secrets:airlock-placeholder-acme@broker.internal.example:13381", GrantID: "grant-acme", ExpiresAt: &ends, Enrollment: "enr-1"}
	beta := ghairlock.Release{Owner: "beta", Profile: "GITHUB_WRITE", Targets: []string{"beta"}, Placeholder: "airlock-placeholder-beta",
		ProxyURL: "http://agent-secrets:airlock-placeholder-beta@broker.internal.example:13381", GrantID: "grant-beta", Enrollment: "enr-1"}
	ca := []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")

	if _, ok, err := ghairlock.Current(mirror, "acme"); ok || err != nil {
		t.Fatalf("Current before any version = %v, %v; want false, nil", ok, err)
	}
	if owners, err := ghairlock.Owners(mirror); owners != nil || err != nil {
		t.Fatalf("Owners before any version = %q, %v; want none", owners, err)
	}
	if err := ghairlock.WriteVersion(mirror, []ghairlock.Release{acme, beta}, ca); err != nil {
		t.Fatal(err)
	}
	for _, want := range []ghairlock.Release{acme, beta} {
		got, ok, err := ghairlock.Current(mirror, want.Owner)
		want.CA = ca
		if !ok || err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Current(%s) = %+v, %v, %v; want %+v", want.Owner, got, ok, err, want)
		}
	}
	if owners, err := ghairlock.Owners(mirror); err != nil || !slices.Equal(owners, []string{"acme", "beta"}) {
		t.Errorf("Owners = %q, %v; want acme and beta", owners, err)
	}
	if _, ok, err := ghairlock.Current(mirror, "gamma"); ok || err != nil {
		t.Errorf("Current(gamma), an owner the version lacks = %v, %v; want false, nil", ok, err)
	}
	if !acme.Live(ends.Add(-time.Second)) || acme.Live(ends) || !beta.Live(ends.Add(1000*time.Hour)) {
		t.Errorf("Live: a grant is live before its end and not at it, and one with no end is live")
	}
}

// PruneVersions keeps the version in force alone, and a version is switched to whole, so the one
// before it reads as it was until the prune.
func TestPruneVersionsKeepsTheVersionInForce(t *testing.T) {
	t.Parallel()
	mirror := filepath.Join(t.TempDir(), "gh-airlock")
	first := ghairlock.Release{Owner: "acme", Profile: "GITHUB_WRITE", Targets: []string{"acme/widget"}, Placeholder: "first", GrantID: "grant-1", Enrollment: "enr-1"}
	second := first
	second.Placeholder, second.GrantID = "second", "grant-2"
	if err := ghairlock.WriteVersion(mirror, []ghairlock.Release{first}, nil); err != nil {
		t.Fatal(err)
	}
	if err := ghairlock.WriteVersion(mirror, []ghairlock.Release{second}, nil); err != nil {
		t.Fatal(err)
	}
	if got := versions(t, mirror); !slices.Equal(got, []string{"v1", "v2"}) {
		t.Fatalf("versions after two writes = %q, want v1 and v2", got)
	}
	if got, ok, err := ghairlock.Current(mirror, "acme"); !ok || err != nil || got.GrantID != "grant-2" {
		t.Fatalf("Current after the second write = %+v, %v, %v; want grant-2", got, ok, err)
	}
	if err := ghairlock.PruneVersions(mirror); err != nil {
		t.Fatal(err)
	}
	if got := versions(t, mirror); !slices.Equal(got, []string{"v2"}) {
		t.Fatalf("versions after the prune = %q, want v2 alone", got)
	}
	if got, ok, err := ghairlock.Current(mirror, "acme"); !ok || err != nil || got.GrantID != "grant-2" {
		t.Fatalf("Current after the prune = %+v, %v, %v; want grant-2", got, ok, err)
	}
	if err := ghairlock.PruneVersions(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Fatalf("PruneVersions of a mirror not yet made = %v, want nil", err)
	}
}

// An attempt reads back as the latest one written, and none before the first; the write leaves
// no file of its own beside it.
func TestAnAttemptReadsBackAsTheLatest(t *testing.T) {
	t.Parallel()
	mirror := filepath.Join(t.TempDir(), "gh-airlock")
	if _, ok, err := ghairlock.LastAttempt(mirror, "acme"); ok || err != nil {
		t.Fatalf("LastAttempt before the first = %v, %v; want false, nil", ok, err)
	}
	at := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	failed := ghairlock.Attempt{Outcome: ghairlock.OutcomeFailed, At: at, Reason: "agent-secrets: exit status 1: not found (NOT_FOUND)"}
	ok := ghairlock.Attempt{Outcome: ghairlock.OutcomeOK, At: at.Add(30 * time.Second)}
	for _, want := range []ghairlock.Attempt{failed, ok} {
		if err := ghairlock.WriteAttempt(mirror, "acme", want); err != nil {
			t.Fatal(err)
		}
		got, found, err := ghairlock.LastAttempt(mirror, "acme")
		if !found || err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("LastAttempt = %+v, %v, %v; want %+v", got, found, err, want)
		}
	}
	entries, err := os.ReadDir(filepath.Join(mirror, "attempts"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "acme.json" {
		t.Fatalf("attempts holds %v (%v), want acme.json alone", entries, err)
	}
}

func TestAStaleMarkIsSetAndCleared(t *testing.T) {
	t.Parallel()
	mirror := t.TempDir()
	if ghairlock.Stale(mirror, "acme") {
		t.Fatal("Stale before any mark")
	}
	if err := ghairlock.MarkStale(mirror, "acme"); err != nil {
		t.Fatal(err)
	}
	if !ghairlock.Stale(mirror, "acme") || ghairlock.Stale(mirror, "beta") {
		t.Fatal("MarkStale(acme) marks acme alone")
	}
	for range 2 {
		if err := ghairlock.ClearStale(mirror, "acme"); err != nil {
			t.Fatalf("ClearStale = %v, want nil, also with no mark left", err)
		}
	}
	if ghairlock.Stale(mirror, "acme") {
		t.Fatal("Stale after ClearStale")
	}
}

// Every reader and writer that takes an owner takes a GitHub login alone: the name is a path under
// the mirror.
func TestTheMirrorRefusesANameNoOwnerHas(t *testing.T) {
	t.Parallel()
	mirror := t.TempDir()
	for _, owner := range []string{"../acme", "Acme", "acme/widget", ""} {
		if _, _, err := ghairlock.Current(mirror, owner); err == nil {
			t.Errorf("Current(%q) took the name", owner)
		}
		if _, _, err := ghairlock.LastAttempt(mirror, owner); err == nil {
			t.Errorf("LastAttempt(%q) took the name", owner)
		}
		if err := ghairlock.WriteAttempt(mirror, owner, ghairlock.Attempt{Outcome: ghairlock.OutcomeOK}); err == nil {
			t.Errorf("WriteAttempt(%q) took the name", owner)
		}
		if err := ghairlock.MarkStale(mirror, owner); err == nil {
			t.Errorf("MarkStale(%q) took the name", owner)
		}
		if err := ghairlock.WriteVersion(mirror, []ghairlock.Release{{Owner: owner}}, nil); err == nil {
			t.Errorf("WriteVersion with the owner %q took the name", owner)
		}
	}
}
