package main

import (
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const rolePushLowArgMax = 1000

const rolePushGapBound = 4096

const rolePushIDsHistory = 2400

func (f *rolePushFixture) checkOptionWords(what string, words []string, option string, count, n, bound int) []string {
	f.t.Helper()
	attached := strings.HasSuffix(option, "=")
	var values []string
	for k, word := range words {
		switch value, ok := strings.CutPrefix(word, option); {
		case attached && ok:
			values = append(values, value)
		case !attached && word == option && k+1 < len(words):
			values = append(values, words[k+1])
		}
	}
	if len(values) != count {
		f.t.Errorf("%s gives %d words of %s, want %d: %.300q", what, len(values), option, count, words)
	}
	var ids, bad []string
	seen := map[string]bool{}
	for _, value := range values {
		word := value
		if attached {
			word = option + value
		}
		if len(word) >= bound {
			f.t.Errorf("%s gives a word of %s of %d bytes, want under %d", what, option, len(word), bound)
		}
		for _, id := range strings.Split(value, " | ") {
			if len(id) != 40 || !rolePushFullID.MatchString(id) || seen[id] {
				bad = append(bad, id)
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(bad) > 0 {
		f.t.Errorf("%s gives %d terms in its words of %s that are no full commit id or one given before, the first %.100q", what, len(bad), option, bad[0])
	}
	if len(ids) != n {
		f.t.Errorf("%s gives %d ids in its words of %s, want %d", what, len(ids), option, n)
	}
	return ids
}

func (f *rolePushFixture) checkIDsHistory(author rolePushIdentity) {
	f.t.Helper()
	run := f.runner(f.setupPath, rolePushImplementer)
	var others []string
	refs := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(run.Out(f.root, f.git, "--git-dir", f.bare, "for-each-ref", "--format=%(refname)%1f%(authorname)%1f%(authoremail)")), "\n") {
		fields := strings.Split(line, "\x1f")
		if len(fields) != 3 || fields[0] == "refs/heads/main" {
			continue
		}
		refs[fields[0]] = true
		if email := strings.TrimSuffix(strings.TrimPrefix(fields[2], "<"), ">"); fields[1] != author.name || email != author.email {
			others = append(others, fields[0]+" by "+fields[1]+" "+fields[2])
		}
	}
	want := map[string]bool{"refs/heads/legion/K-1": true}
	if !maps.Equal(refs, want) {
		f.t.Errorf("origin holds %d refs beside main, want %d, those of the push of -r", len(refs), len(want))
	}
	got, _ := f.remoteCommits(f.bare, "refs/heads/legion/K-1")
	if len(got) != rolePushIDsHistory {
		f.t.Errorf("origin holds %d commits of legion/K-1 above the seed, want %d", len(got), rolePushIDsHistory)
	}
	for _, c := range got {
		if c.name != author.name || c.email != author.email {
			others = append(others, c.id+" by "+c.name+" <"+c.email+">")
		}
	}
	if len(others) > 0 {
		f.t.Errorf("origin holds %d commits with another author than %s <%s>, the first %s", len(others), author.name, author.email, others[0])
	}
}

func rolePushPastTheLimit(argument string, n, limit int) string {
	return "revision `" + argument + "` would go to the push as the ids of its " + strconv.Itoa(n) + " commits, and the push's arguments and environment would not be under " + strconv.Itoa(limit) + " bytes"
}

func (f *rolePushFixture) reviewed(n int) (cs []rolePushChange, want, alone rolePushWant) {
	f.t.Helper()
	impl, rev := rolePushImplementer, rolePushReviewer
	cs = make([]rolePushChange, n)
	alone.same = map[string]rolePushIdentity{}
	for i := range cs {
		c := f.commitOn(rev, impl, "main", rolePushMessage("work "+strconv.Itoa(i+1), "implementer"))
		cs[i] = c
		sent := rolePushSends("push-"+c.change[:12], c, "implementer", impl)
		want.refs = append(want.refs, sent.refs...)
		want.rewrites = append(want.rewrites, sent.rewrites...)
		alone.refs = append(alone.refs, rolePushRef{ref: "refs/heads/push-" + c.change[:12], commits: []rolePushCommit{{change: c.change, author: rev, commit: c.commit}}})
		alone.same[c.commit] = rev
	}
	return cs, want, alone
}

func rolePushCommitIDs(cs []rolePushChange) []string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.commit
	}
	return ids
}

func TestAPushPastTheLimitOfACommandSetsNoAuthor(t *testing.T) {
	t.Parallel()
	impl, rev := rolePushImplementer, rolePushReviewer
	asWritten := func(f *rolePushFixture, n int) ([]string, rolePushWant, rolePushWant) {
		cs, _, alone := f.reviewed(n)
		args := []string{"git", "push", "-c", strings.Join(rolePushCommitIDs(cs), " | ")}
		want := alone
		want.cannotSet, want.cannotSetNames = 1, rolePushPastTheLimit(args[3], n, f.argMax)
		want.noMetaedit, want.snapshots = true, rolePushTakesNoSnapshot
		want.pushed = func(words []string) {
			if !slices.Equal(f.written(words), args) {
				f.t.Errorf("the real push ran with %q, want the role's own words %q", words, args)
			}
		}
		return args, want, alone
	}
	rolePushRunNamed(t, []rolePushNamedRow{
		{name: "-c <C1> | <C2>", alone: true, setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			f.argMax = rolePushLowArgMax
			return asWritten(f, 2)
		}},
		{name: "-c <D> -c mine(), D on E with an empty author, mine() naming M alone", setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			f.argMax = rolePushLowArgMax
			e := f.commitOn(rolePushNobody, rolePushNobody, "main", rolePushMessage("E", "implementer"))
			d := f.commitOn(rev, impl, e.commit, rolePushMessage("D", "implementer"))
			m := f.commitOn(impl, impl, "main", rolePushMessage("M", "implementer"))
			f.jj(rev, "new", "main")
			if got := f.read("mine()"); got.commit != m.commit {
				f.t.Fatalf("the implementer's mine() names %s before the push, want M, %s, alone", got.commit, m.commit)
			}
			args := []string{"git", "push", "-c", d.commit, "-c", "mine()"}
			want := rolePushWant{
				refs: []rolePushRef{
					{ref: "refs/heads/push-" + d.change[:12], commits: []rolePushCommit{{change: d.change, author: rev}, {change: e.change, author: impl}}},
					{ref: "refs/heads/push-" + m.change[:12], commits: []rolePushCommit{{change: m.change, author: impl, commit: m.commit}}},
					{ref: "refs/heads/push-" + e.change[:12], absent: true},
				},
				rewrites:  []rolePushRewrite{{role: "implementer", author: impl, change: e.change, old: e.commit}},
				same:      map[string]rolePushIdentity{m.commit: impl},
				metaedits: 1,
				cannotSet: 1, cannotSetNames: rolePushPastTheLimit(d.commit, 1, f.argMax),
				ids:       []rolePushIDs{rolePushOneIDLine(d.commit), rolePushOneIDLine("mine()")},
				snapshots: rolePushTakesOneSnapshot,
			}
			return args, want, rolePushWant{}
		}},
		{name: "-c <E> | <C>, E with an empty author", setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			f.argMax = rolePushLowArgMax
			e := f.commitOn(rolePushNobody, rolePushNobody, "main", rolePushMessage("work 1", "implementer"))
			c := f.commitOn(rev, impl, "main", rolePushMessage("work 2", "implementer"))
			args := []string{"git", "push", "-c", e.commit + " | " + c.commit}
			want := rolePushWant{
				refs: []rolePushRef{
					{ref: "refs/heads/push-" + e.change[:12], commits: []rolePushCommit{{change: e.change, author: impl}}},
					{ref: "refs/heads/push-" + c.change[:12], commits: []rolePushCommit{{change: c.change, author: rev, commit: c.commit}}},
				},
				rewrites:  []rolePushRewrite{{role: "implementer", author: impl, change: e.change, old: e.commit}},
				same:      map[string]rolePushIdentity{c.commit: rev},
				metaedits: 1,
				cannotSet: 1, cannotSetNames: rolePushPastTheLimit(args[3], 2, f.argMax),
				ids:       []rolePushIDs{{argument: args[3], commits: 2, words: 1, bound: rolePushRevisionBound}},
				snapshots: rolePushTakesOneSnapshot,
			}
			return args, want, rolePushWant{}
		}},
	})
}

func TestAPushUnderTheLimitWithEachArgumentAtItsIDsSetsEveryAuthor(t *testing.T) {
	t.Parallel()
	impl := rolePushImplementer
	arguments := func(f *rolePushFixture, n, bound int, words func(ids []string) []string) ([]string, rolePushWant, rolePushWant) {
		cs, want, alone := f.reviewed(n)
		args := []string{"git", "push"}
		for _, word := range words(rolePushCommitIDs(cs)) {
			args = append(args, "-c", word)
			want.ids = append(want.ids, rolePushIDs{argument: word, commits: strings.Count(word, " | ") + 1, words: 1, bound: bound})
		}
		return args, want, alone
	}
	rolePushRunNamed(t, []rolePushNamedRow{
		{name: "21 -c arguments, each one commit's id", alone: true, setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			return arguments(f, 21, rolePushRevisionBound, func(ids []string) []string { return ids })
		}},
		{name: "-c <C1> | <C2> | <C3>, the bound of a word lowered", setup: func(f *rolePushFixture) ([]string, rolePushWant, rolePushWant) {
			f.bound = rolePushGapBound
			f.argMax = rolePushSize(f.env(f.path, impl)...) + rolePushGapBound
			return arguments(f, 3, rolePushGapBound, func(ids []string) []string { return []string{strings.Join(ids, " | ")} })
		}},
	})
}

const rolePushPartsHistory = 80

const rolePushPartsRoom = 4096

func (f *rolePushFixture) metaeditSizes() []int {
	f.t.Helper()
	data, err := os.ReadFile(f.next + ".environ")
	if err != nil {
		f.t.Fatal(err)
	}
	environs := strings.Split(strings.TrimSuffix(string(data), "\x1e"), "\x1e")
	var sizes []int
	for _, call := range f.calls() {
		if !call.has("metaedit") {
			continue
		}
		if len(sizes) == len(environs) {
			f.t.Fatalf("the recording jj ran more metaedits than the %d environments it wrote", len(environs))
		}
		environ := environs[len(sizes)]
		sizes = append(sizes, rolePushSize(append([]string{f.next}, call.args...)...)+len(environ)+8*strings.Count(environ, "\x00"))
	}
	if len(sizes) != len(environs) {
		f.t.Fatalf("the recording jj ran %d metaedits and wrote %d environments", len(sizes), len(environs))
	}
	return sizes
}

func rolePushSize(words ...string) int {
	size := 0
	for _, word := range words {
		size += len(word) + 1 + 8
	}
	return size
}

func TestAMetaeditPastTheLimitOfACommandRunsInParts(t *testing.T) {
	t.Parallel()
	impl := rolePushImplementer
	rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
		f := newRolePushFixture(t, form, rolePushMeasuresMetaedit)
		f.mutableHistory(rolePushPartsHistory)
		f.argMax = rolePushSize(f.env(f.path, impl)...) + rolePushPartsRoom
		divergent := f.divergence()
		args := []string{"git", "push", "-b", "legion/K-1"}
		code, _, stderr := f.push(impl, args...)
		rewrites, printed := rolePushCountRewrites(stderr)
		f.check(rolePushWant{others: true}, args, code, printed, divergent, 0)
		if rewrites != rolePushPartsHistory {
			t.Errorf("the push printed %d rewrites, want %d; it printed beside them:\n%s", rewrites, rolePushPartsHistory, printed)
		}
		got, _ := f.remoteCommits(f.bare, "refs/heads/legion/K-1")
		var others []string
		for _, c := range got {
			if c.name != impl.name || c.email != impl.email {
				others = append(others, c.id+" by "+c.name+" <"+c.email+">")
			}
		}
		if len(got) != rolePushPartsHistory || len(others) > 0 {
			t.Errorf("origin holds %d commits of legion/K-1 above the seed, %d with another author than the implementer's (%q), want %d, none", len(got), len(others), others, rolePushPartsHistory)
		}
		sizes := f.metaeditSizes()
		if len(sizes) < 2 {
			t.Errorf("the step ran %d metaedits, want the implementer's in two parts or more", len(sizes))
		}
		for i, size := range sizes {
			if size >= f.argMax {
				t.Errorf("metaedit %d of %d took %d bytes of arguments and environment, want under the step's limit, %d", i+1, len(sizes), size, f.argMax)
			}
		}
	})
}
