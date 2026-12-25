package main

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var rolePushWaitingIgnoredForms = []rolePushWaitingForm{
	{name: "--bookmark on @ with --ignore-working-copy", args: []string{"--ignore-working-copy", "git", "push", "--bookmark", "legion/K-1"}, ref: "legion/K-1", bookmark: true},
	{name: "--bookmark on @ with --ignore-working-copy after git push", args: []string{"git", "push", "--ignore-working-copy", "--bookmark", "legion/K-1"}, ref: "legion/K-1", bookmark: true},
}

func (f *rolePushFixture) descendant() (p, e, y, q rolePushChange) {
	f.t.Helper()
	impl, rev := rolePushImplementer, rolePushReviewer
	for _, name := range []string{"be", "by", "bq"} {
		f.track(name)
	}
	q = f.commitOn(rev, impl, "main", rolePushMessage("Q", "implementer"))
	p = f.commitOn(rev, impl, "main", rolePushMessage("P", "implementer"))
	e = f.commitOn(impl, impl, p.commit, rolePushMessage("E", "implementer"))
	y = f.commitOn(impl, impl, e.commit, rolePushMessage("Y", "implementer"))
	f.bookmark("bq", q.commit)
	f.bookmark("be", e.commit)
	f.bookmark("by", y.commit)
	f.jj(impl, "edit", e.commit)
	if mine := strings.Fields(f.jj(impl, "--ignore-working-copy", "log", "--no-graph", "-r", "mine()", "-T", `commit_id ++ "\n"`)); !slices.Equal(mine, []string{y.commit, e.commit}) {
		f.t.Fatalf("the implementer's mine() names %v before the push, want Y and E, %s and %s, alone", mine, y.commit, e.commit)
	}
	f.writeFile(filepath.Join(f.repo, "waiting.txt"), rolePushWaitingContent)
	return p, e, y, q
}

func rolePushDescendantRows() []rolePushNamedRow {
	impl, rev := rolePushImplementer, rolePushReviewer
	written := func(c rolePushChange) rolePushCommit {
		return rolePushCommit{change: c.change, author: impl, file: "waiting.txt", content: rolePushWaitingContent}
	}
	rewritten := func(c rolePushChange) rolePushCommit { return rolePushCommit{change: c.change, author: impl} }
	held := func(c rolePushChange) rolePushCommit {
		return rolePushCommit{change: c.change, author: rev, commit: c.commit}
	}
	rewrite := func(c rolePushChange) rolePushRewrite {
		return rolePushRewrite{role: "implementer", author: impl, change: c.change, old: c.commit}
	}
	return []rolePushNamedRow{
		{name: "-r mine(), mine() naming E on be and Y on by, @ brought back to E with a waiting write", alone: true, setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			p, e, y, q := f.descendant()
			refs := func(under rolePushCommit) []rolePushRef {
				return []rolePushRef{
					{ref: "refs/heads/be", commits: []rolePushCommit{written(e), under}},
					{ref: "refs/heads/by", commits: []rolePushCommit{written(y), written(e), under}},
					{ref: "refs/heads/bq"},
				}
			}
			want := rolePushWant{
				refs: refs(rewritten(p)), rewrites: []rolePushRewrite{rewrite(p)}, same: map[string]rolePushIdentity{q.commit: rev},
				ids: []rolePushIDs{{argument: "mine()", commits: 2, words: 1, bound: rolePushRevisionBound}},
			}
			alone := rolePushWant{refs: refs(held(p)), same: map[string]rolePushIdentity{p.commit: rev, q.commit: rev}}
			return []string{"git", "push", "-r", "mine()"}, want, alone
		}},
		{name: "-b bq --named n=heads(mine()), heads(mine()) naming Y, @ brought back to E with a waiting write", alone: true, setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			p, e, y, q := f.descendant()
			refs := func(underY, onQ rolePushCommit) []rolePushRef {
				return []rolePushRef{
					{ref: "refs/heads/n", commits: []rolePushCommit{written(y), written(e), underY}},
					{ref: "refs/heads/bq", commits: []rolePushCommit{onQ}},
					{ref: "refs/heads/be"}, {ref: "refs/heads/by"},
				}
			}
			want := rolePushWant{
				refs: refs(rewritten(p), rewritten(q)), rewrites: []rolePushRewrite{rewrite(p), rewrite(q)},
				ids: []rolePushIDs{rolePushOneIDLine("heads(mine())")},
			}
			alone := rolePushWant{refs: refs(held(p), held(q)), same: map[string]rolePushIdentity{p.commit: rev, q.commit: rev}}
			return []string{"git", "push", "-b", "bq", "--named", "n=heads(mine())"}, want, alone
		}},
		{name: "-c <a hidden commit id of Y>, nothing to rewrite, @ brought back to E with a waiting write", bothForms: true, setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			f.track("be")
			f.track("by")
			e := f.commitOn(impl, impl, "main", rolePushMessage("E", "implementer"))
			h := f.commitOn(impl, impl, e.commit, rolePushMessage("Y", "implementer"))
			f.jj(impl, "describe", "-r", h.commit, "-m", rolePushMessage("Y, described again", "implementer"))
			y := f.read(h.change)
			f.bookmark("be", e.commit)
			f.bookmark("by", y.commit)
			f.jj(impl, "edit", e.commit)
			f.writeFile(filepath.Join(f.repo, "waiting.txt"), rolePushWaitingContent)
			want := rolePushWant{
				refs: []rolePushRef{
					{ref: "refs/heads/push-" + y.change[:12], commits: []rolePushCommit{written(y), written(e)}},
					{ref: "refs/heads/be"}, {ref: "refs/heads/by"},
				},
				ids:        []rolePushIDs{rolePushOneIDLine(h.commit)},
				noMetaedit: true, snapshots: rolePushTakesOneSnapshot,
			}
			return []string{"git", "push", "-c", h.commit}, want, rolePushWant{}
		}},
	}
}

func TestADescendantOfTheWorkingCopyGoesWithItsWaitingWrite(t *testing.T) {
	t.Parallel()
	rolePushRunNamed(t, rolePushDescendantRows())
}

func (f *rolePushFixture) opsSince(op string) []string {
	f.t.Helper()
	var descriptions []string
	for line := range strings.SplitSeq(f.jj(rolePushImplementer, "--ignore-working-copy", "op", "log", "--no-graph", "-T", `id ++ " " ++ description.first_line() ++ "\n"`), "\n") {
		id, description, _ := strings.Cut(line, " ")
		if id == op {
			return descriptions
		}
		descriptions = append(descriptions, description)
	}
	f.t.Fatalf("the operation log holds no operation %s", op)
	return nil
}

// If this test fails because it is brittle, delete it.
func TestTheStepsCommandsRunOneAfterAnother(t *testing.T) {
	t.Parallel()
	type row struct {
		name      string
		form      rolePushWaitingForm
		rewrite   bool
		behaviour string
		setup     func(f *rolePushFixture) ([]string, rolePushWant)
		after     func(f *rolePushFixture, stderr string)
		bothForms bool
	}
	var rows []row
	for _, waiting := range rolePushWaitingForms {
		rows = append(rows, row{name: waiting.name, form: waiting, rewrite: true})
	}
	for _, waiting := range rolePushWaitingIgnoredForms {
		rows = append(rows, row{name: waiting.name + ", a commit to rewrite", form: waiting, rewrite: true, bothForms: waiting.args[0] == "--ignore-working-copy"})
	}
	const another = "another@example.invalid"
	quiet := rolePushWaitingForm{name: "--bookmark on @ with --quiet", args: []string{"--quiet", "git", "push", "--bookmark", "legion/K-1"}, ref: "legion/K-1", bookmark: true}
	rows = append(rows,
		row{name: rolePushWaitingForms[0].name + ", a snapshot that prints on standard error", form: rolePushWaitingForms[0], rewrite: true, behaviour: rolePushSnapshotPrints,
			after: func(f *rolePushFixture, stderr string) {
				if n := strings.Count(stderr, rolePushSnapshotLine); n != 1 {
					f.t.Errorf("the push printed %q %d times, want once, as its snapshot printed it:\n%s", rolePushSnapshotLine, n, stderr)
				}
			}},
		row{name: quiet.name + ", a snapshot that prints on standard error", form: quiet, rewrite: true, behaviour: rolePushSnapshotPrints, bothForms: true,
			after: func(f *rolePushFixture, stderr string) {
				if n := strings.Count(stderr, rolePushSnapshotLine); n != 0 {
					f.t.Errorf("the push printed %q %d times, want none, as its snapshot prints it under the role's --quiet:\n%s", rolePushSnapshotLine, n, stderr)
				}
			}},
		row{name: "--bookmark on a commit to rewrite, @ outside the push with an empty author and a waiting write, the push's own --config user.email=<X>", rewrite: true, bothForms: true,
			setup: func(f *rolePushFixture) ([]string, rolePushWant) {
				c := f.commitOn(rolePushReviewer, rolePushImplementer, "main", rolePushMessage("work", "implementer"))
				f.bookmark("legion/K-1", c.commit)
				f.jj(rolePushNobody, "new", "main")
				f.writeFile(filepath.Join(f.repo, "waiting.txt"), rolePushWaitingContent)
				return []string{"git", "push", "--bookmark", "legion/K-1", "--config", "user.email=" + another}, rolePushSends("legion/K-1", c, "implementer", rolePushImplementer)
			},
			after: func(f *rolePushFixture, _ string) {
				if got := f.jj(rolePushImplementer, "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", "author.email()"); got != another {
					f.t.Errorf("@'s author's email is %q after the push, want %q, the push's own --config user.email", got, another)
				}
			}},
	)
	for _, waiting := range rolePushWaitingForms {
		rows = append(rows, row{name: rolePushWaitingRow(waiting, false).name, form: waiting})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ignores := slices.Contains(row.form.args, "--ignore-working-copy")
			setup := row.setup
			if setup == nil {
				setup = func(f *rolePushFixture) ([]string, rolePushWant) {
					_, want := f.waiting(row.form, row.rewrite)
					return row.form.args, want
				}
			}
			rolePushForEach(t, row.bothForms, func(t *testing.T, form rolePushForm) {
				if ignores {
					twin := newRolePushFixture(t, form, "")
					c, _ := twin.waiting(row.form, row.rewrite)
					before, divergent := twin.op(), twin.divergence()
					code, _, stderr := twin.alone(rolePushImplementer, row.form.args...)
					twin.check(rolePushWant{
						refs: []rolePushRef{{ref: "refs/heads/" + row.form.ref, commits: []rolePushCommit{{change: c.change, author: rolePushReviewer, commit: c.commit, lacks: "waiting.txt"}}}},
						same: map[string]rolePushIdentity{c.commit: rolePushReviewer},
					}, row.form.args, code, stderr, divergent, 0)
					if ops := twin.opsSince(before); slices.Contains(ops, "snapshot working copy") {
						t.Errorf("jj alone added the operations %q, newest first, want no snapshot of the working copy", ops)
					}
				}
				f := newRolePushFixtureWithTiming(t, form, cmp.Or(row.behaviour, rolePushRecords), true)
				args, want := setup(f)
				want.snapshots = rolePushTakesNoSnapshot
				if row.rewrite && !ignores {
					want.snapshots = rolePushTakesOneSnapshot
				}
				before, divergent := f.op(), f.divergence()
				code, _, stderr := f.push(rolePushImplementer, args...)
				f.check(want, args, code, stderr, divergent, 0)
				if row.after != nil {
					row.after(f, stderr)
				}
				calls := f.calls()
				for _, call := range calls {
					if call.start <= 0 || call.end <= 0 {
						t.Fatalf("the recording jj did not time %q: start %d, end %d", call.args, call.start, call.end)
					}
				}
				f.checkCompared(calls, !ignores)
				pushes := f.oneRealPush(calls)
				push := calls[pushes]
				steps := slices.Delete(slices.Clone(calls), pushes, pushes+1)
				isMetaedit := func(c rolePushCall) bool { return c.has("metaedit") }
				if slices.ContainsFunc(steps, isMetaedit) != row.rewrite {
					t.Errorf("the recording jj ran %v before the push, want the step's metaedit among them: %v", steps, row.rewrite)
				}
				slices.SortFunc(steps, func(a, b rolePushCall) int { return cmp.Compare(a.start, b.start) })
				for i, call := range steps {
					if !call.has("--ignore-working-copy") && slices.ContainsFunc(steps[:i], isMetaedit) {
						t.Errorf("the step ran %q with no --ignore-working-copy, a snapshot after its first metaedit", call.args)
					}
					if i > 0 && call.start < steps[i-1].end {
						t.Errorf("the step ran %q from %d before %q ended at %d", call.args, call.start, steps[i-1].args, steps[i-1].end)
					}
					if push.start < call.end {
						t.Errorf("the real push started at %d, before the step's %q ended at %d", push.start, call.args, call.end)
					}
				}
				ops := f.opsSince(before)
				taken := slices.Index(ops, "snapshot working copy")
				switch {
				case ignores:
					if taken >= 0 {
						t.Errorf("the push added the operations %q, newest first, want no snapshot of the working copy", ops)
					}
				case taken < 0 || slices.Contains(ops[taken+1:], "snapshot working copy"):
					t.Errorf("the push added the operations %q, newest first, want one snapshot of the working copy", ops)
				case slices.ContainsFunc(ops[taken+1:], func(op string) bool { return strings.HasPrefix(op, "edit commit metadata") }):
					t.Errorf("the push added the operations %q, newest first, want its snapshot older than each metaedit", ops)
				}
			})
		})
	}
}
