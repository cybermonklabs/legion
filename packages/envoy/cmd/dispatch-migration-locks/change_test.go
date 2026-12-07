package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func addedNames(migrations []pgmigrate.Migration) []string {
	names := make([]string, len(migrations))
	for i, m := range migrations {
		names[i] = m.Name
	}
	return names
}

// A head that adds no forward migration, only a rollback script and Go, makes the built check
// print the commits it compared and say that no forward migration was added, and pass, without
// resolving a release or opening a database: the database URL it is given names a port that
// refuses every connection, so any open of it would fail the run.
func TestAChangeThatAddsNoForwardMigrationSaysSoAndPasses(t *testing.T) {
	t.Parallel()
	r, commits := releaseFixture(t, files(
		migration("9_things.down.sql"), "drop table things;\n",
		"packages/envoy/internal/dispatch/api/later.go", "package api\n\nconst later = \"select * from things\"\n",
	))
	refused := "postgres://nobody@" + testport.Refused(t) + "/postgres?sslmode=disable&connect_timeout=5"
	code, output := runCheckCommand(t, r.dir, refused)
	if code != 0 {
		t.Fatalf("the check of a head that adds no forward migration exited %d, want 0:\n%s", code, output)
	}
	for _, want := range []string{
		"dispatch-migration-locks: head " + commits["HEAD"],
		"dispatch-migration-locks: base " + commits["base"],
		"no forward migration added",
		"dispatch-migration-locks: ok",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("the check's output lacks %q:\n%s", want, output)
		}
	}
	for _, absent := range []string{"newest release", "PostgreSQL", "setup ", "judge "} {
		if strings.Contains(output, absent) {
			t.Errorf("the check of a head that adds no forward migration went on to %q:\n%s", absent, output)
		}
	}
}

// The base is the merge base of HEAD and origin/main. On a pull request whose main moved on, it is
// the commit the branch left main at, not main's head, so a migration main added after it is not
// the change's. In a merge group built on the group ahead, it is still the merge base with main,
// not the group ahead (merge_group.base_sha), so the group judges every entry's added migration;
// either way the added migrations come back in version order, not in the order they were added.
func TestTheBaseIsTheMergeBaseWithMain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("pull request", func(t *testing.T) {
		t.Parallel()
		r, commits := releaseFixture(t, twoAddedMigrations...)
		ch, err := readChange(ctx, r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if ch.Base != commits["base"] || ch.Main != commits["main"] || ch.Head != commits["HEAD"] {
			t.Errorf("readChange = base %s, main %s, head %s; want base %s (the merge base), main %s, head %s",
				ch.Base, ch.Main, ch.Head, commits["base"], commits["main"], commits["HEAD"])
		}
		if want := []string{"20261207110000_gadgets.up.sql", "20261207120000_gadget_widgets.up.sql"}; !slices.Equal(addedNames(ch.Added), want) {
			t.Errorf("added = %v, want %v: in version order, and none of main's after the base", addedNames(ch.Added), want)
		}
	})

	t.Run("merge group", func(t *testing.T) {
		t.Parallel()
		r, commits := releaseFixture(t)
		r.git("checkout", "--quiet", "-b", "gh-readonly-queue/main/pr-2", commits["main"])
		ahead := r.change("the group ahead", map[string]string{migration("20261207100000_ahead.up.sql"): "create table ahead (id bigint);\n"})
		own := r.change("this group's entry", map[string]string{migration("20261207095000_own.up.sql"): "create table own (id bigint);\n"})
		ch, err := readChange(ctx, r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if ch.Base != commits["main"] || ch.Base == ahead || ch.Head != own {
			t.Errorf("readChange = base %s, head %s; want base %s, main's head, not the group ahead %s (merge_group.base_sha), and head %s",
				ch.Base, ch.Head, commits["main"], ahead, own)
		}
		if want := []string{"20261207095000_own.up.sql", "20261207100000_ahead.up.sql"}; !slices.Equal(addedNames(ch.Added), want) {
			t.Errorf("added = %v, want %v: every entry of the group, in version order", addedNames(ch.Added), want)
		}
	})
}

// The newest release is the commit scripts/build-dispatch-build.sh --previous-release --resolve
// prints: the newest legion-envoy-v* tag in the merge base's history, here the tag below the base,
// not the newer tag after the base on the head's branch, nor the newest tag on main after the base.
func TestTheNewestReleaseIsTheTagTheBuildScriptResolves(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r, commits := releaseFixture(t, twoAddedMigrations...)
	release, note, err := resolveRelease(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if tagged := r.git("rev-parse", "legion-envoy-v30.12.0^{commit}"); release != tagged || release != commits["release"] {
		t.Errorf("the release is %s, want %s, the commit of legion-envoy-v30.12.0, the newest tag below the base", release, tagged)
	}
	if !strings.Contains(note, "legion-envoy-v30.12.0") {
		t.Errorf("the script's note %q does not name the tag it chose", note)
	}
	// Both newer tags are real and newer, and neither is in the base's history.
	headTag, mainTag := r.git("rev-parse", "legion-envoy-v30.13.0^{commit}"), r.git("rev-parse", "legion-envoy-v30.14.0^{commit}")
	if headTag != commits["head1"] || mainTag != commits["main"] || release == headTag || release == mainTag {
		t.Errorf("tags after the base: v30.13.0 %s (want the head's first commit %s), v30.14.0 %s (want main %s); the release %s must be neither",
			headTag, commits["head1"], mainTag, commits["main"], release)
	}
}
