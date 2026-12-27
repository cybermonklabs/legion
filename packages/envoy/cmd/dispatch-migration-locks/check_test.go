package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const allPass = "one-table=PASS statement-bound=PASS reader-wait=PASS writer-bound=PASS hold=PASS"

func baselineOver(t *testing.T, set fstest.MapFS, sql string, covers ...string) string {
	t.Helper()
	covered := fstest.MapFS{}
	for _, name := range covers {
		covered[migrationsDir+"/"+name] = set[migrationsDir+"/"+name]
	}
	migrations, err := pgmigrate.LoadBuilt(covered, migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("0", 40)
	text := "-- pgmigrate:baseline\n-- pgmigrate:from " + commit + "\n-- pgmigrate:release " + commit + "\n"
	for _, m := range migrations {
		text += pgmigrate.CoveredRecord(m).Line() + "\n"
	}
	return text + sql
}

func smallBase(t *testing.T) fstest.MapFS {
	t.Helper()
	base := migrationSet(map[string]string{
		"1_people.up.sql":  "create table people (id bigint primary key, name text);\n",
		"3_widgets.up.sql": "create table widgets (id bigint primary key, name text);\n",
	})
	base[migrationsDir+"/2_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineOver(t, base,
		"create table people (id bigint primary key, name text);\ncreate index people_from_baseline on people (name);\n", "1_people.up.sql"))}
	return base
}

func TestEachAdditionIsJudgedOnTheBaseAndTheAdditionsBeforeIt(t *testing.T) {
	k, out := testChecker(t)
	const first, second = "20261207110000_gadgets.up.sql", "20261207120000_gadget_note.up.sql"
	passed, err := k.check(judgingContext(t), fixtureChange(t, smallBase(t), map[string]string{
		first:  "create table gadgets (id bigint primary key);\n",
		second: "set local lock_timeout = '500ms';\nset local statement_timeout = '1s';\nalter table gadgets add column note text;\n",
	}))
	output := out.String()
	if err != nil || !passed {
		t.Fatalf("the change passed %t (%v), want true:\n%s", passed, err, output)
	}
	for _, name := range []string{first, second} {
		if got := linesWith(output, "migration="+name, allPass); len(got) != 1 {
			t.Errorf("%s has %d passing summaries, want 1:\n%s", name, len(got), output)
		}
	}
	for _, base := range []string{"1_people.up.sql", "2_baseline.up.sql", "3_widgets.up.sql"} {
		if judged := linesWith(output, "migration="+base); len(judged) > 0 {
			t.Errorf("the base's %s was judged: %q", base, judged)
		}
	}
	want := []string{
		"setup base 2_baseline.up.sql: applied, the base's baseline",
		"setup base 1_people.up.sql: covered by the base's baseline",
		"setup base 3_widgets.up.sql: applied",
		"setup " + first + ": applied before the migrations after it, which is no verdict of it",
	}
	if got := linesWith(output, "setup "); !slices.Equal(got, want) {
		t.Errorf("the log names the setup as\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := linesWith(output, "migration="+second, "table=public.gadgets", "reader-wait=", "writer-wait="); len(got) != 1 {
		t.Errorf("the table that the first addition creates got no sessions under the second:\n%s", output)
	}
	for i := 1; i < len(k.runs); i++ {
		if k.runs[i].Began.Before(k.runs[i-1].End) {
			t.Errorf("the timed run %q began before %q ended", k.runs[i].Name, k.runs[i-1].Name)
		}
	}
	if len(k.runs) != 6 {
		t.Errorf("%d timed runs, want 6: one alone and one inspected for each migration, and two under the sessions on gadgets: %+v", len(k.runs), k.runs)
	}
}

func TestARoleSettingOfOneAdditionReachesTheNextOnesPrefix(t *testing.T) {
	k, out := testChecker(t)
	passed, err := k.check(judgingContext(t), fixtureChange(t, smallBase(t), map[string]string{
		"20261207110000_role_memory.up.sql": `do $$ begin
			execute format('alter role %I in database %I set work_mem = %L', current_user, current_database(), '7MB');
		end $$;`,
		"20261207120000_needs_role_memory.up.sql": "select 1 / (current_setting('work_mem') = '7MB')::integer;\n",
	}))
	if err != nil || !passed {
		t.Fatalf("a migration that needs the role setting of the one before it passed %t (%v), want true:\n%s", passed, err, out.String())
	}
}

func TestAnAddedBaselineIsRecordedAndNotJudged(t *testing.T) {
	k, out := testChecker(t)
	base := smallBase(t)
	const baseline, after = "20261207110000_baseline.up.sql", "20261207120000_after.up.sql"
	passed, err := k.check(judgingContext(t), fixtureChange(t, base, map[string]string{
		baseline: baselineOver(t, base, "lock table people in access exclusive mode;\n", "1_people.up.sql", "3_widgets.up.sql"),
		after:    "create table after_baseline (id bigint);\n",
	}))
	output := out.String()
	if err != nil || !passed {
		t.Fatalf("the change passed %t (%v), want true:\n%s", passed, err, output)
	}
	if got := linesWith(output, "recorded "+baseline+", not judged"); len(got) != 1 || len(linesWith(output, "migration="+baseline)) > 0 {
		t.Errorf("the log does not say once that the added baseline is recorded and not judged:\n%s", output)
	}
	if got := linesWith(output, "migration="+after, allPass); len(got) != 1 {
		t.Errorf("the migration after the baseline has %d passing summaries, want 1:\n%s", len(got), output)
	}
}

func TestAnAdditionThatFailsLeavesTheOnesAfterItUnjudged(t *testing.T) {
	k, out := testChecker(t)
	const bad, after = "20261207110000_bad.up.sql", "20261207120000_after.up.sql"
	passed, err := k.check(judgingContext(t), fixtureChange(t, smallBase(t), map[string]string{
		bad:   "insert into widgets (no_such_column) values (1);\n",
		after: "create table after_bad (id bigint);\n",
	}))
	output := out.String()
	if err != nil || passed {
		t.Fatalf("the change passed %t (%v), want false:\n%s", passed, err, output)
	}
	if got := linesWith(output, "migration="+bad, "incomplete lock observation", "no_such_column", "42703"); len(got) == 0 {
		t.Errorf("no line names %s's own error:\n%s", bad, output)
	}
	if got := linesWith(output, "NOT JUDGED "+after, bad); len(got) != 1 {
		t.Errorf("the log does not say once that %s is not judged since %s did not apply:\n%s", after, bad, output)
	}
}

func TestAChangeThatAddsNoMigrationPassesWithoutAServer(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	k := &checker{out: &out, shares: 4}
	passed, err := k.check(t.Context(), fixtureChange(t, smallBase(t), nil))
	if err != nil || !passed || !strings.HasPrefix(out.String(), "no added migrations") {
		t.Errorf("the check passed %t (%v) and said %q, want true and that nothing is added", passed, err, out.String())
	}
}

type cancelAfter struct {
	bytes.Buffer
	text   string
	cancel context.CancelCauseFunc
	cause  error
}

func (c *cancelAfter) Write(p []byte) (int, error) {
	n, err := c.Buffer.Write(p)
	if strings.Contains(c.Buffer.String(), c.text) {
		c.cancel(c.cause)
	}
	return n, err
}

func TestADeadlineNamesEveryMigrationThatItLeftUnjudged(t *testing.T) {
	k, _ := testChecker(t)
	ctx, cancel := context.WithCancelCause(judgingContext(t))
	defer cancel(nil)
	const quick, second, third = "20261207110000_quick.up.sql", "20261207120000_second.up.sql", "20261207130000_third.up.sql"
	out := &cancelAfter{text: "migration=" + quick + " lock-bound=", cancel: cancel, cause: errors.New("the target's time ended")}
	k.out = out
	passed, err := k.check(ctx, fixtureChange(t, smallBase(t), map[string]string{
		quick:  "create table quick (id bigint);\n",
		second: "create table second (id bigint);\n",
		third:  "create table third (id bigint);\n",
	}))
	if err != nil || passed {
		t.Fatalf("the check passed %t (%v) with two migrations unjudged:\n%s", passed, err, out.String())
	}
	for _, name := range []string{second, third} {
		if got := linesWith(out.String(), "NOT JUDGED "+name, splitRemedy); len(got) != 1 {
			t.Errorf("the log does not name %s once as unjudged, with the remedy:\n%s", name, out.String())
		}
	}
	if got := linesWith(out.String(), "NOT JUDGED "+quick); len(got) != 0 {
		t.Errorf("the log calls the judged %s unjudged:\n%s", quick, out.String())
	}
}

func TestTheSharesJudgeEachAdditionOnce(t *testing.T) {
	t.Parallel()
	judged := make([]int, 23)
	var sizes []int
	for share := range 4 {
		positions := assigned(len(judged), share, 4)
		sizes = append(sizes, len(positions))
		for _, i := range positions {
			judged[i]++
		}
	}
	if want := []int{6, 6, 6, 5}; !slices.Equal(sizes, want) {
		t.Errorf("four shares of 23 migrations hold %v, want %v", sizes, want)
	}
	if slices.ContainsFunc(judged, func(times int) bool { return times != 1 }) {
		t.Errorf("the 23 migrations are judged %v times, want once each", judged)
	}
}

func TestTheApplyCommandRunsTheStoresRunner(t *testing.T) {
	p, ctx := testPostgres(t), judgingContext(t)
	c, err := p.copyOf(ctx, p.seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.discard(); err != nil {
			t.Error(err)
		}
	})
	set, dir := smallBase(t), t.TempDir()
	if err := os.CopyFS(dir, set); err != nil {
		t.Fatal(err)
	}
	migrations, err := pgmigrate.LoadBuilt(set, migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(store.DSNSetting, c.url(applyingRole, applicationDatabase))
	var out bytes.Buffer
	if err := run(ctx, []string{"apply", "--set", dir}, &out); err != nil {
		t.Fatal(err)
	}
	if err := verifyRecorded(ctx, c.admin, migrations); err != nil {
		t.Error(err)
	}
}

func TestTheCommandComparesTheHeadThatItIsGiven(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	staged := filepath.Join(dir, "files", filepath.FromSlash(storeDir))
	base := migrationSet(map[string]string{"1_kept.up.sql": "create table kept (id bigint);\n"})
	if err := os.CopyFS(staged, base); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.WriteFile(state, []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"check", "--base-state", state, "--head", staged}, &out); err != nil || !strings.HasPrefix(out.String(), "no added migrations") {
		t.Errorf("a head that is its own base gives %v and %q, want a pass that says nothing is added", err, out.String())
	}
}

func TestTheCommandRefusesInputItCannotJudge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"no_command", nil, "check or apply"},
		{"another_command", []string{"judge"}, "check or apply"},
		{"no_base", []string{"check"}, errNoBase.Error()},
		{"a_share_past_the_last", []string{"check", "--share", "5/4"}, "5/4"},
		{"a_share_with_more_text", []string{"check", "--share", "1/4x"}, "1/4x"},
		{"no_set", []string{"apply"}, "--set"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := run(t.Context(), row.args, &out); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("run(%q) = %v, want an error that names %q", row.args, err, row.want)
			}
		})
	}
}
