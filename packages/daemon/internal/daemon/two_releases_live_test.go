//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTwoReleasesLive runs the unmodified clients of the earlier release set, the tree of
// legion-v40.10.15 (the last release before the task cutover), against this checkout's Dispatch
// server and Envoy listener, with the released task daemon A (legion-v59.1.3) and then with this
// checkout's daemon B. Each part boots its own services and writes what the earlier clients did;
// at its end the part compares that record with the operations testdata/two-releases/inventory.tsv
// names for it, and fails on an operation the run did not make, on one made under another client
// version than the inventory pins, or on a launch that no confirmed task and attempt of Dispatch
// accounts for. Before a part boots anything, it reads the earlier release's own cases and fails
// on a request, CLI command or client call they make that no row of the inventory lists.
//
//nolint:paralleltest // each part gives the process back the operator's own environment (fixtureenv.Live).
func TestTwoReleasesLive(t *testing.T) {
	part := os.Getenv(twoReleasesPartEnv)
	declared := slices.Sorted(func(yield func(string) bool) {
		for name := range twoReleasesParts {
			if !yield(name) {
				return
			}
		}
	})
	if !slices.Equal(declared, slices.Sorted(slices.Values(twoReleasesPartNames))) {
		t.Fatalf("the parts %v have code, and the parts %v are declared (twoReleasesPartNames, TWO_RELEASES_PARTS in scripts/e2e/lib/proofs.bzl): make them the same", declared, twoReleasesPartNames)
	}
	if part == "" {
		t.Fatalf("%s names no part; each part boots its own services and runs alone: one of %v", twoReleasesPartEnv, twoReleasesPartNames)
	}
	run, known := twoReleasesParts[part]
	if !known {
		t.Fatalf("%s is %q; the parts are %v", twoReleasesPartEnv, part, twoReleasesPartNames)
	}
	t.Run(part, func(t *testing.T) {
		r := newTwoReleasesRun(t, part)
		run(r)
		r.compare()
	})
}

const twoReleasesPartEnv = "TWO_RELEASES_PART"

const twoReleasesClientEnv = "LEGION_E2E_TWO_RELEASES_CLIENT"

const twoReleasesDaemonAEnv = "LEGION_E2E_TWO_RELEASES_DAEMON_A"

const twoReleasesCommit = "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4"

const twoReleasesDaemonACommit = "42f3fd732fbc027913c1fac3ba204dd153ce5044"

var twoReleasesPartNames = []string{"a", "b", "events", "imported", "imported-steps", "roles", "routes"}

var twoReleasesParts = map[string]func(*twoReleasesRun){
	"a":              twoReleasesA,
	"b":              twoReleasesB,
	"events":         twoReleasesEvents,
	"imported":       twoReleasesImported,
	"imported-steps": twoReleasesImportedSteps,
	"roles":          twoReleasesRoles,
	"routes":         twoReleasesRoutes,
}

type twoReleasesRun struct {
	t    *testing.T
	part string
	tree string
	bun  string
	once sync.Once

	rows     []twoReleasesRow
	versions map[string]string

	mu       sync.Mutex
	ops      []twoReleasesOp
	launches []twoReleasesLaunch
}

type twoReleasesOp struct {
	ID      string
	Daemon  string
	Outcome string
	Launch  *twoReleasesLaunch
	Detail  string
	Version string
}

type twoReleasesLaunch struct {
	Daemon    string
	Issue     string
	Task      string
	Attempt   string
	Launch    int
	Session   string
	Confirmed bool
}

func (l twoReleasesLaunch) String() string {
	return fmt.Sprintf("daemon %s issue %s task %q attempt %q launch %d session %s (confirmed %t)",
		l.Daemon, l.Issue, l.Task, l.Attempt, l.Launch, l.Session, l.Confirmed)
}

func newTwoReleasesRun(t *testing.T, part string) *twoReleasesRun {
	t.Helper()
	tree := os.Getenv(twoReleasesClientEnv)
	if !filepath.IsAbs(tree) {
		t.Fatalf("%s must name the extracted tree of the earlier release set (commit %s)", twoReleasesClientEnv, twoReleasesCommit)
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	return &twoReleasesRun{t: t, part: part, tree: tree, bun: bun, rows: loadTwoReleasesInventory(t)}
}

func (r *twoReleasesRun) client() string {
	r.t.Helper()
	r.once.Do(func() {
		testwait.WithinPolling(r.t, twoReleasesUnpack, 50*time.Millisecond, "two-releases.sh to unpack the earlier tree "+r.tree, func() bool {
			_, unpacked := os.Stat(r.tree + ".unpacked")
			_, failed := os.Stat(r.tree + ".failed")
			return unpacked == nil || failed == nil
		})
		if _, err := os.Stat(r.tree + ".failed"); err == nil {
			log, _ := os.ReadFile(r.tree + ".log")
			r.t.Fatalf("two-releases.sh could not unpack the earlier tree %s: %s", r.tree, log)
		}
		for _, path := range []string{
			"scripts/e2e/owner-steps-client.ts",
			"packages/pi-shared/src/daemon-client.ts",
			"packages/envoy-client/src/delivery.ts",
			"node_modules",
		} {
			if _, err := os.Stat(filepath.Join(r.tree, path)); err != nil {
				r.t.Fatalf("the earlier tree %s lacks %s: %v", r.tree, path, err)
			}
		}
		versions, err := twoReleasesPackageVersions(r.tree)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := checkTwoReleasesInventory(liveCheckout(r.t), r.tree, r.rows, versions); err != nil {
			r.t.Fatal(err)
		}
		r.versions = versions
	})
	return r.tree
}

const twoReleasesUnpack = 30 * time.Second

func (r *twoReleasesRun) record(op twoReleasesOp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if op.Version == "" {
		op.Version = r.clientVersion(op.ID)
	}
	r.ops = append(r.ops, op)
	r.t.Logf("two releases: %s daemon %q client %s outcome %q%s %s", op.ID, op.Daemon, op.Version, op.Outcome, launchNote(op.Launch), op.Detail)
}

func (r *twoReleasesRun) clientVersion(id string) string {
	r.client()
	i := slices.IndexFunc(r.rows, func(row twoReleasesRow) bool { return row.ID == id })
	if i < 0 {
		return ""
	}
	name, _ := twoReleasesPackage(r.rows[i].Version)
	version, ok := r.versions[name]
	if !ok {
		return name + " (absent from the earlier tree)"
	}
	return name + "@" + version
}

func (r *twoReleasesRun) observed(launch twoReleasesLaunch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.launches = append(r.launches, launch)
	r.t.Logf("two releases: observed launch %s", launch)
}

func launchNote(l *twoReleasesLaunch) string {
	if l == nil {
		return ""
	}
	return " in " + l.String()
}

type twoReleasesRow struct {
	ID        string
	Surface   string
	Change    string
	Client    string
	Version   string
	Operation string
	Status    string
	Parts     []string
	Expect    string
	Consumer  string
}

const twoReleasesInventory = "packages/daemon/internal/daemon/testdata/two-releases/inventory.tsv"

var twoReleasesStatuses = []string{"existing", "refusal", "accepted-break", "earlier-refusal", "new-only", "out-of-scope"}

func loadTwoReleasesInventory(t *testing.T) []twoReleasesRow {
	t.Helper()
	rows, err := readTwoReleasesInventory(filepath.Join(liveCheckout(t), twoReleasesInventory))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func twoReleasesDaemonOf(part string) string {
	switch part {
	case "a":
		return "A"
	case "b", "imported", "imported-steps", "roles", "routes":
		return "B"
	default:
		return ""
	}
}

func twoReleasesRowDaemon(row twoReleasesRow, part string) string {
	if row.Status == "earlier-refusal" {
		return "earlier"
	}
	return twoReleasesDaemonOf(part)
}

func (r *twoReleasesRun) compare() {
	t := r.t
	t.Helper()
	r.client()
	r.mu.Lock()
	ops, launches := slices.Clone(r.ops), slices.Clone(r.launches)
	r.mu.Unlock()
	if err := compareTwoReleases(r.part, r.rows, ops, launches); err != nil {
		t.Fatal(err)
	}
	t.Logf("two releases: part %s made every one of its inventory operations and every launch is a confirmed task attempt (%d operations, %d launches)", r.part, len(ops), len(launches))
}

func compareTwoReleases(part string, rows []twoReleasesRow, ops []twoReleasesOp, launches []twoReleasesLaunch) error {
	daemon := twoReleasesDaemonOf(part)
	var problems []string
	known := map[string]twoReleasesRow{}
	for _, row := range rows {
		known[row.ID] = row
	}
	for _, op := range ops {
		row, ok := known[op.ID]
		if !ok {
			problems = append(problems, fmt.Sprintf("the run recorded the operation %s, which the inventory does not list", op.ID))
			continue
		}
		if !slices.Contains(row.Parts, part) {
			problems = append(problems, fmt.Sprintf("the run recorded the operation %s, which the inventory gives to the parts %v, not %s", op.ID, row.Parts, part))
		}
		if want := twoReleasesRowDaemon(row, part); op.Daemon != want {
			problems = append(problems, fmt.Sprintf("the operation %s ran with daemon %q, want %q in part %s", op.ID, op.Daemon, want, part))
		}
		if op.Version != row.Version {
			problems = append(problems, fmt.Sprintf("the operation %s ran with client version %s, want %s", op.ID, op.Version, row.Version))
		}
	}
	for _, row := range rows {
		if !slices.Contains(row.Parts, part) {
			continue
		}
		want, rowDaemon := row.Expect, twoReleasesRowDaemon(row, part)
		var made int
		var got []string
		for _, op := range ops {
			if op.ID != row.ID {
				continue
			}
			made++
			if op.Daemon == rowDaemon && op.Version == row.Version {
				got = append(got, op.Outcome)
			}
		}
		switch {
		case made == 0:
			problems = append(problems, fmt.Sprintf("the run lacks operation %s (%s %s of %s %s) against daemon %q: an incomplete comparison cannot qualify",
				row.ID, row.Surface, row.Operation, row.Client, row.Version, rowDaemon))
		case slices.ContainsFunc(got, func(outcome string) bool { return outcome != want }):
			problems = append(problems, fmt.Sprintf("the operation %s (%s of %s) got %v against daemon %q, want %s", row.ID, row.Operation, row.Client, got, rowDaemon, want))
		}
	}
	all := slices.Clone(launches)
	for _, op := range ops {
		if op.Launch != nil {
			all = append(all, *op.Launch)
		}
	}
	for _, launch := range all {
		if launch.Task == "" || launch.Attempt == "" || launch.Launch <= 0 {
			problems = append(problems, fmt.Sprintf("the launch %s names no task attempt: a positional run cannot qualify", launch))
			continue
		}
		if !launch.Confirmed {
			problems = append(problems, fmt.Sprintf("the launch %s is not confirmed as its task's attempt in Dispatch", launch))
		}
		if launch.Daemon != daemon {
			problems = append(problems, fmt.Sprintf("the launch %s was made by daemon %q, want %q in part %s", launch, launch.Daemon, daemon, part))
		}
	}
	if part != "events" && part != "imported-steps" && part != "routes" && len(all) == 0 {
		problems = append(problems, "the run observed no launch, so no operation ran in a confirmed task attempt")
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("the comparison of part %s is incomplete:\n%s", part, strings.Join(problems, "\n"))
}
