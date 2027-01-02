package waysback

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type fixtureRepository struct {
	t   *testing.T
	dir string
}

func newFixtureRepository(t *testing.T) *fixtureRepository {
	t.Helper()
	r := &fixtureRepository{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *fixtureRepository) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=runner fixture", "GIT_AUTHOR_EMAIL=runner@example.com",
		"GIT_COMMITTER_NAME=runner fixture", "GIT_COMMITTER_EMAIL=runner@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes each file (path, content; an empty content deletes the path) and commits them.
func (r *fixtureRepository) commit(message string, files ...string) string {
	r.t.Helper()
	for i := 0; i+1 < len(files); i += 2 {
		path := filepath.Join(r.dir, filepath.FromSlash(files[i]))
		if files[i+1] == "" {
			if err := os.Remove(path); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(files[i+1]), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

const (
	fixtureMigrations = "packages/daemon/internal/store/migrations/"
	fixtureOutbox     = `package record

import (
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type OutboxKind string

const (
	OutboxKindNotice              OutboxKind = "notice"
	OutboxKindStateChange         OutboxKind = stateevent.KindChange
	OutboxKindStateBoot           OutboxKind = stateevent.KindBoot
	OutboxKindTaskLaunchExecution OutboxKind = workerevent.TaskLaunchExecutionKind
)

const notAKind = "not_a_kind"
`
	fixtureStateEvent = `package stateevent

const (
	KindChange    = "state_change"
	KindAdmission = "state_admission"
	KindBoot      = "state_boot"
)
`
)

func TestTheManifestBuilderReadsTheTargetsMigrationsKindsAndFeatures(t *testing.T) {
	t.Parallel()
	r := newFixtureRepository(t)
	r.commit("the base",
		fixtureMigrations+"0001_init.up.sql", "select 1;\n",
		fixtureMigrations+"20260101000000_first.up.sql", "select 1;\n",
		fixtureMigrations+"BUILD.bazel", "# not a migration\n",
		"packages/daemon/internal/record/outbox.go", fixtureOutbox,
		"packages/daemon/internal/record/outbox_dispatch.go", "package record\n\nconst OutboxKindPlanRecord OutboxKind = \"plan_record\"\n",
		// A kind written as a conversion, and two kinds of one line.
		"packages/daemon/internal/record/outbox_converted.go", "package record\n\nconst (\n\tOutboxKindPodHold = OutboxKind(\"pod_hold\")\n\tOutboxKindGrouped, OutboxKindPaired OutboxKind = \"grouped\", \"paired\"\n)\n",
		"packages/daemon/internal/record/outbox_test.go", "package record\n\nconst OutboxKindTestOnly OutboxKind = \"test_only\"\n",
		"packages/daemon/internal/stateevent/stateevent.go", fixtureStateEvent,
		"packages/daemon/internal/workerevent/kinds.go", "package workerevent\n\nconst TaskLaunchExecutionKind = \"task_launch_execution\"\n")
	moved := r.commit("the feature whose procedure moves into the store later", "notes/moved.txt", "moved\n")
	target := r.commit("the target", fixtureMigrations+"20260102000000_second.up.sql", "select 1;\n")
	r.git("tag", "legion-v1.0.0", target)
	late := r.commit("a feature after the target", "notes/late.txt", "late\n")
	r.commit("the release after",
		fixtureMigrations+"20260103000000_third.up.sql", "select 1;\n",
		"packages/daemon/internal/store/moved_way_back.sql", "update outbox set payload = '{}' where project = '<PROJECT>';\n",
		"packages/daemon/internal/store/late_way_back.sql", "update outbox set payload = '{}' where project = '<PROJECT>';\n")

	built, err := buildManifest(t.Context(), r.dir, "legion-v1.0.0", []Feature{{"late_way_back.sql", late}, {"moved_way_back.sql", moved}})
	if err != nil {
		t.Fatalf("build the manifest of the target: %v", err)
	}
	want := Manifest{
		Format:      ManifestFormat,
		Revision:    target,
		Migrations:  []int{1, 20260101000000, 20260102000000},
		OutboxKinds: []string{"grouped", "notice", "paired", "plan_record", "pod_hold", "state_admission", "state_boot", "state_change", "task_launch_execution"},
		Procedures: []ProcedureAnswer{
			{File: "late_way_back.sql", Feature: late, Applies: true},
			// The target lacks moved_way_back.sql, and holds the feature it takes back.
			{File: "moved_way_back.sql", Feature: moved, Applies: false},
		},
	}
	if !reflect.DeepEqual(built, want) {
		t.Fatalf("built\n\t%+v\nwant\n\t%+v", built, want)
	}
}

func TestTheManifestBuilderRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	r := newFixtureRepository(t)
	base := r.commit("the base",
		fixtureMigrations+"0001_init.up.sql", "select 1;\n",
		"packages/daemon/internal/record/outbox.go", fixtureOutbox,
		"packages/daemon/internal/stateevent/stateevent.go", fixtureStateEvent,
		"packages/daemon/internal/workerevent/kinds.go", "package workerevent\n\nconst TaskLaunchExecutionKind = \"task_launch_execution\"\n")
	feature := r.commit("a feature", "notes/feature.txt", "feature\n")
	r.commit("a target with no migration", fixtureMigrations+"0001_init.up.sql", "")
	noMigration := r.git("rev-parse", "HEAD")
	r.git("checkout", "-q", "-b", "kindless", base)
	kindless := r.commit("a target whose record holds no kind",
		"packages/daemon/internal/record/outbox.go", "package record\n\ntype OutboxKind string\n",
		"packages/daemon/internal/stateevent/stateevent.go", "")
	target := func(branch, message string, files ...string) string {
		r.git("checkout", "-q", "-b", branch, base)
		return r.commit(message, files...)
	}
	joined := target("joined", "a target whose OutboxKind constant joins two strings",
		"packages/daemon/internal/record/outbox_joined.go", "package record\n\nconst OutboxKindJoined OutboxKind = \"joined\" + \"_kind\"\n")
	converted := target("converted", "a target whose untyped OutboxKind constant converts what the builder cannot read",
		"packages/daemon/internal/record/outbox_lowered.go", "package record\n\nconst prefix = \"lowered\"\n\nconst OutboxKindLowered = OutboxKind(prefix + \"_kind\")\n")
	aliased := target("aliased", "a target whose untyped OutboxKind constant names another constant",
		"packages/daemon/internal/record/outbox_alias.go", "package record\n\nconst OutboxKindAlias = OutboxKindNotice\n")
	stateJoined := target("state-joined", "a target whose stateevent kind joins two strings",
		"packages/daemon/internal/stateevent/stateevent.go", "package stateevent\n\nconst (\n\tKindChange    = \"state_change\"\n\tKindAdmission = \"state_admission\"\n\tKindBoot      = \"state_boot\"\n\tKindJoined    = \"state\" + \"_joined\"\n)\n")
	r.git("checkout", "-q", "-b", "gitlink", base)
	r.commit("a record that names no stateevent kind", "packages/daemon/internal/record/outbox.go", "package record\n\ntype OutboxKind string\n\nconst OutboxKindNotice OutboxKind = \"notice\"\n")
	r.git("rm", "-q", "packages/daemon/internal/stateevent/stateevent.go")
	r.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",packages/daemon/internal/stateevent/stateevent.go")
	r.git("commit", "-q", "-m", "a target whose stateevent.go is a submodule, which git cannot show")
	gitlink := r.git("rev-parse", "HEAD")
	shallow := filepath.Join(t.TempDir(), "shallow")
	r.git("clone", "-q", "--depth", "1", "--branch", "main", "file://"+r.dir, shallow)
	features := []Feature{{"feature_way_back.sql", feature}}
	for _, tc := range []struct {
		name, repository, target string
		features                 []Feature
		says                     string
	}{
		{"a revision the repository lacks", r.dir, "legion-v9.9.9", features, "legion-v9.9.9"},
		{"a feature commit the repository lacks", r.dir, base, []Feature{{"feature_way_back.sql", strings.Repeat("0", 40)}}, "feature_way_back.sql"},
		{"a target with no migration", r.dir, noMigration, features, "migration"},
		{"a target whose record holds no outbox kind", r.dir, kindless, features, "kind"},
		{"an OutboxKind constant whose value the builder cannot read", r.dir, joined, features, "OutboxKindJoined"},
		{"an untyped OutboxKind constant whose value the builder cannot read", r.dir, converted, features, "OutboxKindLowered"},
		{"an untyped OutboxKind constant that names another constant", r.dir, aliased, features, "OutboxKindAlias"},
		{"a stateevent kind whose value the builder cannot read", r.dir, stateJoined, features, "KindJoined"},
		{"a stateevent.go that is no file", r.dir, gitlink, features, "stateevent.go at " + gitlink + " is no file git can show"},
		{"a shallow clone, whose ancestry is cut", shallow, "HEAD", features, "shallow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if built, err := buildManifest(t.Context(), tc.repository, tc.target, tc.features); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("buildManifest = %+v, %v; want an error naming %q", built, err, tc.says)
			}
		})
	}
}

// legion-v30.47.0 tags this commit. The tag is not fetched into every checkout; the commit is
// on main.
const legionV30470 = "af2e0f8545044c2cd0e6648b43bbc5961682c943"

// legionV30470Manifest is store's copy: its tests take that release back from head.
const legionV30470Manifest = "../store/testdata/ways-back/legion-v30.47.0.json"

func TestTheManifestOfLegionV30470MatchesItsCopy(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(legionV30470Manifest)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := ReadManifest(strings.NewReader(string(text)))
	if err != nil {
		t.Fatalf("read %s: %v", legionV30470Manifest, err)
	}
	// Head holds these four, below legion-v30.47.0's newest migration, which that release lacks: a
	// selection by version alone would keep them.
	if newest := slices.Max(copied.Migrations); newest != 20261221145941 {
		t.Fatalf("the copy's newest migration is %d, want 20261221145941", newest)
	}
	for _, late := range []int{20261212082621, 20261221094715, 20261221102339, 20261221115720} {
		if slices.Contains(copied.Migrations, late) {
			t.Errorf("the copy holds %d, which landed after legion-v30.47.0", late)
		}
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skipf("UNKNOWN: this test runs outside a git checkout (%v), so it cannot build legion-v30.47.0's manifest to compare", err)
	}
	if err := exec.Command("git", "-C", strings.TrimSpace(string(root)), "cat-file", "-e", legionV30470+"^{commit}").Run(); err != nil {
		t.Skipf("UNKNOWN: this checkout lacks %s, legion-v30.47.0, so the test cannot build its manifest to compare: %v", legionV30470, err)
	}
	built, err := BuildManifest(t.Context(), strings.TrimSpace(string(root)), legionV30470)
	if err != nil {
		t.Fatalf("build legion-v30.47.0's manifest: %v", err)
	}
	if !reflect.DeepEqual(built, copied) {
		t.Fatalf("legion-v30.47.0's manifest is\n\t%+v\nits copy is\n\t%+v", built, copied)
	}
}

// TestTheCopyOfLegionV30470sManifestAgreesWithThisRelease checks the copy without git, so CI's
// Bazel tests, which run with no checkout, check it too.
func TestTheCopyOfLegionV30470sManifestAgreesWithThisRelease(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(legionV30470Manifest)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := ReadManifest(strings.NewReader(string(text)))
	if err != nil {
		t.Fatalf("read %s: %v", legionV30470Manifest, err)
	}
	if copied.Revision != legionV30470 {
		t.Errorf("the copy names the revision %s, want legion-v30.47.0's %s", copied.Revision, legionV30470)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	// legion-v30.47.0 holds each migration of this release up to its newest, but the four that
	// landed later below it.
	late := []int{20261212082621, 20261221094715, 20261221102339, 20261221115720}
	var want []int
	for _, m := range all {
		if m.Version <= 20261221145941 && !slices.Contains(late, m.Version) {
			want = append(want, m.Version)
		}
	}
	if !slices.Equal(copied.Migrations, want) {
		t.Errorf("the copy holds %d migrations, want the %d of this release up to 20261221145941 but the four that landed later: a new migration below it, or a copy that changed", len(copied.Migrations), len(want))
	}
	var answered []Feature
	for _, answer := range copied.Procedures {
		answered = append(answered, Feature{File: answer.File, Commit: answer.Feature})
	}
	features := slices.SortedFunc(slices.Values(Features), func(a, b Feature) int { return strings.Compare(a.File, b.File) })
	if !slices.Equal(answered, features) {
		t.Errorf("the copy answers for %v, want each procedure of waysback.Features with its feature commit, %v", answered, features)
	}
	if len(copied.OutboxKinds) != 52 || !slices.IsSorted(copied.OutboxKinds) || len(slices.Compact(slices.Clone(copied.OutboxKinds))) != 52 {
		t.Errorf("the copy names %d outbox kinds, want legion-v30.47.0's 52, sorted and each once", len(copied.OutboxKinds))
	}
}
