//go:build twobuild

// The fixture the supersede rollback row (twobuild_supersede_test.go) runs, and the builds it
// boots. An explicit supersede run takes the fixture the supersede-fixture command selected and
// built, as every row of the suite does then (twobuild_supersede_fixture_test.go). An ordinary run
// selects the synthetic pair itself, over the commit DISPATCH_MIGRATION_BASE names and this tree,
// as the command's select would (pgmigratetest.NewSupersedeFixture), and builds each variant the
// command would (SupersedeFixture.Build): the base's own code, taken out of the repository with git
// archive and built where it was extracted, with the fixture's files added by build overlays, and
// this tree's migration-only program the same way; this tree's head adds before, L and N by an
// overlay too. Neither tree's files on disk are written, and both readers that boot over the
// head's skip row are the ones the base ships.

package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testcheckout"
)

// migrationBaseVariable names the commit the L-only release is built from: the base the run's tree
// lands onto. That is a pull request's base branch head, a stacked branch's parent before it is
// retargeted, and main once it is retargeted or merges main forward. Where it is unset, the base is
// the previous build that a release dispatch names (previousCommitVariable), as at a release tag
// the change base is the tag itself, else the change base CI's test legs pass to
// dispatch_twobuild_supersede_test and dispatch_twobuild_supersede_same_test (changeBaseVariable,
// which .github/scripts/edited-migrations-base.sh writes), as the store's apply-order test reads it.
// No build of this tree stands in for it: with none of the
// three set, the row skips outside CI and fails in CI (testdb.SkipOutsideCI), as the apply-order
// test does; set but empty, or naming no commit that is a base of this tree, it fails. An explicit
// supersede run's fixture names its own base, which the variable, where set, must name too.
const migrationBaseVariable = "DISPATCH_MIGRATION_BASE"

// previousCommitVariable is the commit or tag a release dispatch of ci.yaml names as the previous
// build (two-builds-previous). dispatch_twobuild_supersede_test inherits it beside LEGION_BASE_SHA.
// Only the release route sets it, and that route runs the target for its release-comparison tag.
// dispatch_twobuild_supersede_same_test inherits LEGION_BASE_SHA alone, and every other twobuild
// scenario skips the row.
const previousCommitVariable = "TWO_BUILDS_PREVIOUS"

// changeBaseVariable is the commit the change lands onto, which each test leg of CI exports
// (.github/scripts/with-legion-base.sh) and dispatch_twobuild_supersede_test and
// dispatch_twobuild_supersede_same_test inherit.
const changeBaseVariable = "LEGION_BASE_SHA"

// supersedeRelease is one build the row boots: what a log line and a failure call it, its
// binary, the web app it serves, and the commit its /healthz names, empty for this tree's
// unstamped builds, whose /healthz names null.
type supersedeRelease struct {
	name, binary, webDist, commit string
}

// supersedeScenario is the fixture the row runs, its two migration-only programs, and the build of
// each release it boots, by the release: landed, plain for the synthetic pair alone, and head.
// selection is an explicit run's selection, nil in an ordinary run.
type supersedeScenario struct {
	fixture   pgmigratetest.SupersedeFixture
	selection *supersedeSelection
	drivers   supersedeDrivers
	releases  map[string]supersedeRelease
}

// supersedeScenarioOf is the row's fixture and builds, each release serving page, and logs what
// each is: the fixture's identity, the base's and the candidate's commits, each synthetic file's
// checksum and each variant's identity, and each binary.
func supersedeScenarioOf(t *testing.T, page string) supersedeScenario {
	t.Helper()
	var s supersedeScenario
	if selection := selectedSupersede(t); selection != nil {
		s = selectedSupersedeScenario(t, selection, page)
	} else {
		s = ordinarySupersedeScenario(t, page)
	}
	f := s.fixture
	t.Logf("the supersede fixture %s: the %s pair, N %s (sha256:%s, recorded as %s) superseding L %s (recorded as %s), before version %d; the base %s (module %s, migrations %s); the candidate %s (module %s, migrations %s, dirty %t); case %s sha256:%s; shared real migrations whose bytes differ: %v",
		f.ID, f.Pair, f.Superseding.Name, f.Superseding.Checksum, f.Superseding.Recorded, f.Landed.Name, f.Landed.Recorded, f.BeforeVersion,
		f.Base.Commit, f.Base.Module, f.Base.Migrations, f.Candidate.Commit, f.Candidate.Module, f.Candidate.Migrations, f.Candidate.Dirty,
		f.CaseFile.Source, f.CaseFile.Checksum, f.SharedDifferences)
	for _, name := range slices.Sorted(maps.Keys(f.Synthetic)) {
		t.Logf("synthetic file %s: sha256:%s", name, pgmigrate.Checksum([]byte(f.Synthetic[name])))
	}
	for _, variant := range f.BuiltVariants() {
		holds, err := f.Holds(variant)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("variant %s: identity %s, the code of %s, holding %v", variant, f.Variants[variant], f.Source(variant).Commit, holds)
	}
	t.Logf("migration-only programs: the base's %s; the candidate's %s", s.drivers.old, s.drivers.head)
	for _, release := range slices.Sorted(maps.Keys(s.releases)) {
		t.Logf("release %s: %s (%s)", release, s.releases[release].name, s.releases[release].binary)
	}
	return s
}

// selectedSupersedeScenario is an explicit run's: the fixture's own migration-only programs and
// servers, each verified (readSupersedeSelection), and this tree's own build as the head, which the
// staged synthetic files are part of. Where DISPATCH_MIGRATION_BASE is set, it must name the
// fixture's base, since the named scenario and the suite run one base.
func selectedSupersedeScenario(t *testing.T, selection *supersedeSelection, page string) supersedeScenario {
	t.Helper()
	f := selection.fixture
	if _, set := os.LookupEnv(migrationBaseVariable); set {
		if _, base := migrationBase(t); base != f.Base.Commit {
			t.Fatalf("%s names the base %s, and the supersede fixture %s (%s=%s) was selected over the base %s: the named scenario and the suite run one base",
				migrationBaseVariable, base, f.ID, supersedeManifestVariable, selection.manifest, f.Base.Commit)
		}
	}
	binaries := map[string]string{
		pgmigratetest.SupersedeLanded: selection.path(pgmigratetest.SupersedeLanded, "envoy-dispatch"),
		pgmigratetest.SupersedeHead:   cmdtest.Build(t, "envoy-dispatch"),
	}
	if f.Pair == pgmigratetest.SupersedeSynthetic {
		binaries[pgmigratetest.SupersedePlain] = selection.path(pgmigratetest.SupersedePlain, "envoy-dispatch")
	}
	return supersedeScenario{fixture: f, selection: selection, drivers: selection.drivers(), releases: supersedeReleases(f, page, binaries)}
}

// ordinarySupersedeScenario selects the synthetic pair over the base DISPATCH_MIGRATION_BASE names
// and this tree, and builds each of its variants: the base's migration-only program and its two
// servers in the base's extracted tree, this tree's migration-only program, and this tree's head,
// each with the fixture's files its variant holds added by an overlay. Each variant but this
// tree's migration-only program must be the base's code: the commit its source tree records (the
// extracted archive's COMMIT, SupersedeFixture.Build), not the variable that named the base, is
// the recorded base, or the row fails naming the variant. This tree is the checkout's
// packages/envoy (testcheckout): under Bazel the test runs in its runfiles tree, whose links hold
// only the target's files, and where neither a go build nor an overlay of a migration finds them.
func ordinarySupersedeScenario(t *testing.T, page string) supersedeScenario {
	t.Helper()
	root, base := migrationBase(t)
	baseTree := extractBase(t, root, base)
	thisTree := testcheckout.In(t, filepath.Join("..", ".."))
	head, err := pgmigratetest.SupersedeGit(root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	status, err := pgmigratetest.SupersedeGit(root, "status", "--porcelain", "--", "packages/envoy")
	if err != nil {
		t.Fatal(err)
	}
	baseSide, err := pgmigratetest.ReadSupersedeTree("the base", baseTree, pgmigratetest.SupersedeSource{Commit: base})
	if err != nil {
		t.Fatalf("%s: %v", baseTree, err)
	}
	candidateSide, err := pgmigratetest.ReadSupersedeTree("this tree", thisTree, pgmigratetest.SupersedeSource{Commit: head, Dirty: status != ""})
	if err != nil {
		t.Fatalf("%s: %v", thisTree, err)
	}
	f, err := pgmigratetest.NewSupersedeFixture(baseSide, candidateSide, nil, nil)
	if err != nil {
		t.Fatalf("select the synthetic supersede pair of the base %s and this tree: %v", base, err)
	}
	// Each build's time is the time this call took, a memoised build's wait included, so a run's
	// log says what each variant adds to the job.
	timed := func(what string, build func() string) string {
		t.Helper()
		started := time.Now()
		binary := build()
		t.Logf("build time: %s took %s (%s)", what, time.Since(started).Round(time.Millisecond), binary)
		return binary
	}
	binaries := map[string]string{}
	for _, variant := range f.BuiltVariants() {
		tree := baseTree
		if variant == pgmigratetest.SupersedeHeadDriver {
			tree = thisTree
		}
		plan, err := f.Build(variant, tree, t.TempDir())
		if err != nil {
			t.Fatalf("the %s build: %v", variant, err)
		}
		if variant != pgmigratetest.SupersedeHeadDriver && plan.Commit != f.Base.Commit {
			t.Fatalf("the %s build is the code of %s, and the recorded base is %s: every variant but %s is the base's own code", variant, plan.Commit, f.Base.Commit, pgmigratetest.SupersedeHeadDriver)
		}
		binaries[variant] = timed("the "+variant+" build of "+plan.Commit, func() string {
			return cmdtest.BuildCommand(t, cmdtest.Command{
				Name: "supersede-" + variant + "-" + plan.Binary, Dir: plan.Dir, Target: plan.Target, Flags: plan.Flags, Env: plan.Env,
			})
		})
	}
	files, err := f.Files(pgmigratetest.SupersedeHead)
	if err != nil {
		t.Fatal(err)
	}
	migrations := filepath.Join(thisTree, filepath.FromSlash(pgmigratetest.SupersedeStoreMigrations))
	add := map[string]string{}
	for name, text := range files {
		add[filepath.Join(migrations, name)] = text
	}
	overlay, err := pgmigratetest.WriteSupersedeCandidateOverlay(t.TempDir(), add)
	if err != nil {
		t.Fatalf("the head's overlay: %v", err)
	}
	binaries[pgmigratetest.SupersedeHead] = timed("this tree's head", func() string {
		return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-supersede-head", Flags: []string{"-overlay", overlay}})
	})
	return supersedeScenario{
		fixture:  f,
		drivers:  supersedeDrivers{old: binaries[pgmigratetest.SupersedeOldDriver], head: binaries[pgmigratetest.SupersedeHeadDriver]},
		releases: supersedeReleases(f, page, binaries),
	}
}

// supersedeReleases are the releases of f, each of binaries, by its variant, serving page: the old
// ones the base's code, whose /healthz must name the base f records, and the head this tree's
// unstamped build.
func supersedeReleases(f pgmigratetest.SupersedeFixture, page string, binaries map[string]string) map[string]supersedeRelease {
	releases := map[string]supersedeRelease{
		pgmigratetest.SupersedeLanded: {
			name:    fmt.Sprintf("the base %s's server, holding L %s and not N (the L-only release)", f.Base.Commit, f.Landed.Name),
			binary:  binaries[pgmigratetest.SupersedeLanded],
			webDist: page,
			commit:  f.Base.Commit,
		},
		pgmigratetest.SupersedeHead: {
			name:    fmt.Sprintf("this tree's head, holding L %s and N %s", f.Landed.Name, f.Superseding.Name),
			binary:  binaries[pgmigratetest.SupersedeHead],
			webDist: page,
		},
	}
	if f.Pair == pgmigratetest.SupersedeSynthetic {
		releases[pgmigratetest.SupersedePlain] = supersedeRelease{
			name:    fmt.Sprintf("the base %s's server, holding before alone and neither L nor N", f.Base.Commit),
			binary:  binaries[pgmigratetest.SupersedePlain],
			webDist: page,
			commit:  f.Base.Commit,
		}
	}
	return releases
}

// migrationBase answers the checkout's root, the top of the work tree of the checkout's directory
// of this package (testcheckout.Dir: the working directory under go test, and under Bazel, whose
// runfiles tree is in no repository, the checkout its .bazelversion runfile links to, as
// dispatch-build-test.sh finds it), and the full sha of the base: the commit
// migrationBaseVariable names, else the one previousCommitVariable names, else the one
// changeBaseVariable names, each read only where the one before it is unset. With none set, it
// skips the test outside CI and fails it in CI (testdb.SkipOutsideCI). It fails the test when
// migrationBaseVariable is set but empty, and where pgmigratetest.ResolveSupersedeBase refuses the
// commit the variable it read names: one the checkout does not hold, HEAD itself, whose code is
// this tree's, or one that is not an ancestor of HEAD, which no tree landing on it ran before.
func migrationBase(t *testing.T) (string, string) {
	t.Helper()
	variable := migrationBaseVariable
	named, set := os.LookupEnv(variable)
	if !set {
		for _, fallback := range []string{previousCommitVariable, changeBaseVariable} {
			if value := strings.TrimSpace(os.Getenv(fallback)); value != "" {
				variable, named, set = fallback, value, true
				break
			}
		}
	}
	if !set {
		testdb.SkipOutsideCI(t, "%s, %s and %s name no commit: set %s to the base this tree lands onto, which the L-only release is built from: "+
			"what .github/scripts/edited-migrations-base.sh prints, a pull request's base branch head (a stacked branch's parent before it is retargeted), "+
			"or git merge-base HEAD origin/main once it is retargeted or merges main forward",
			migrationBaseVariable, previousCommitVariable, changeBaseVariable, migrationBaseVariable)
	}
	named = strings.TrimSpace(named)
	if named == "" {
		t.Fatalf("%s is set but empty: name the base this tree lands onto, which the L-only release is built from", variable)
	}
	here := testcheckout.Dir(t)
	root, err := pgmigratetest.SupersedeGit(here, "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatalf("find the checkout this test runs in: %v", err)
	}
	commit, head, err := pgmigratetest.ResolveSupersedeBase(root, named)
	if err != nil {
		t.Fatalf("%s: %v", variable, err)
	}
	t.Logf("the base: %s=%s, commit %s, an ancestor of HEAD %s", variable, named, commit, head)
	return root, commit
}

// extractBase writes packages/envoy of commit, as git archive answers it, under a directory of the
// test's own, and answers that packages/envoy (pgmigratetest.ExtractSupersedeSource), which builds
// as a module of its own, as the server image builds it.
func extractBase(t *testing.T, root, commit string) string {
	t.Helper()
	started := time.Now()
	extracted, err := pgmigratetest.ExtractSupersedeSource(root, commit, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := pgmigratetest.SupersedeGit(root, "rev-parse", commit+":packages/envoy")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the base's source: git archive %s packages/envoy (tree %s), extracted unchanged into %s in %s",
		commit, tree, extracted, time.Since(started).Round(time.Millisecond))
	return extracted
}
