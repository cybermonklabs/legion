//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	t10Project = "ARC"
	t10Arch    = "acme/arch"
	t10Infra   = "acme/infra"
	t10Side    = "acme/side"
	t10Limit   = 3 * time.Second
)

type t10Component struct {
	Made, Changed string
	Title, Parent string
	Deps          string
}

type t10Rig struct {
	*twoBuilds
	github  *githubtest.ArchitectureGitHub
	commits map[string]map[string]string
}

func (r *t10Rig) tree(t *testing.T, p *dispatchProcess) map[string]t10Component {
	t.Helper()
	var tree struct {
		Components []struct {
			ID           string  `json:"id"`
			Title        string  `json:"title"`
			Parent       *string `json:"parent"`
			Dependencies []struct {
				ID   string  `json:"id"`
				Kind *string `json:"kind"`
			} `json:"dependencies"`
		} `json:"components"`
	}
	getJSON(t, p, "/api/v1/projects/"+t10Project+"/architecture", &tree)
	read := map[string]t10Component{}
	for _, component := range tree.Components {
		held := t10Component{Title: component.Title}
		if component.Parent != nil {
			held.Parent = *component.Parent
		}
		var deps []string
		for _, dependency := range component.Dependencies {
			kind := "null"
			if dependency.Kind != nil {
				kind = *dependency.Kind
			}
			deps = append(deps, dependency.ID+":"+kind)
		}
		slices.Sort(deps)
		held.Deps = strings.Join(deps, ",")
		var answer struct {
			Node struct {
				MadeAt    *string `json:"made_at"`
				ChangedAt *string `json:"changed_at"`
			} `json:"node"`
		}
		getJSON(t, p, "/api/v1/references?to="+url.QueryEscape("dispatch://"+t10Project+"/component/"+component.ID), &answer)
		held.Made, held.Changed = t10Time(t, answer.Node.MadeAt), t10Time(t, answer.Node.ChangedAt)
		read[component.ID] = held
	}
	return read
}

func t10Time(t *testing.T, text *string) string {
	t.Helper()
	if text == nil {
		return "none"
	}
	at, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		t.Fatal(err)
	}
	return at.UTC().Format("2006-01-02T15:04:05.000000Z")
}

func t10Problems(t *testing.T, b *twoBuilds, processes ...*dispatchProcess) {
	t.Helper()
	for _, p := range processes {
		seen := map[string]int{}
		for line := range strings.SplitSeq(p.Output.String(), "\n") {
			if strings.Contains(line, "SQLSTATE") || strings.Contains(line, "does not exist") || strings.Contains(line, "panic") || strings.Contains(line, "deadlock") {
				short := line
				if at := strings.Index(line, "msg="); at >= 0 {
					short = line[at:]
				}
				if len(short) > 400 {
					short = short[:400]
				}
				seen[short]++
			}
		}
		t.Logf("LOG the %s wrote %d kinds of lines that name a database error", b.buildName(p), len(seen))
		shown := 0
		for line, count := range seen {
			if shown++; shown > 25 {
				break
			}
			t.Logf("LOG %s: %d times: %s", b.buildName(p), count, line)
			if !strings.Contains(line, "ci_merged_head_runs") {
				t.Errorf("LOG the %s wrote a database error: %s", b.buildName(p), line)
			}
		}
	}
}

func (r *t10Rig) both(t *testing.T, when string) map[string]t10Component {
	t.Helper()
	older, newer := r.tree(t, r.previous()), r.tree(t, r.current())
	if !maps.Equal(older, newer) {
		t.Fatalf("%s: the two builds read different components\n%s: %v\n%s: %v", when, r.previousName(), older, r.currentName(), newer)
	}
	if apart := r.apart(t); apart != 0 {
		t.Fatalf("%s: %d rows differ between components and component_facts", when, apart)
	}
	t.Logf("OK %s: both builds read %v", when, newer)
	return newer
}

func (r *t10Rig) apart(t *testing.T) int {
	t.Helper()
	return migrateRead[int](t, r.database, `
		select count(*)::int from components c full join component_facts f on f.project_key = c.project_key and f.id = c.id
		where c.id is null or f.id is null and num_nonnulls(c.made_at, c.changed_at, c.digest) > 0
		   or f.id is not null and (c.made_at, c.changed_at, c.digest) is distinct from (f.made_at, f.changed_at, f.digest)`)
}

func (r *t10Rig) importAt(t *testing.T, p *dispatchProcess, commit string) {
	t.Helper()
	r.github.MoveHead(commit)
	importComponents(t, p, t10Arch, commit)
	for name, text := range r.commits[commit] {
		id := strings.TrimSuffix(name, ".md")
		head, prose, _ := strings.Cut(strings.TrimPrefix(text, "---\n"), "---\n")
		title, paths := "", "{}"
		for line := range strings.SplitSeq(head, "\n") {
			if value, is := strings.CutPrefix(line, "title: "); is {
				title = value
			}
			if value, is := strings.CutPrefix(line, "paths: "); is {
				paths = strings.NewReplacer("[", "{", "]", "}").Replace(value)
			}
		}
		if stored := migrateRead[string](t, r.database, `select format('%s|%s|%s', title, btrim(prose, E'\n '), paths) from components where project_key = $1 and id = $2`,
			t10Project, id); stored != title+"|"+strings.TrimSpace(prose)+"|"+paths {
			t.Errorf("TEXT the %s imported %s as %q, want %q, %q and %q", r.buildName(p), name, stored, title, strings.TrimSpace(prose), paths)
		}
	}
}

// keys shows that a project's key cannot change under its components, so that the triggers, which do not fire on
// project_key, miss nothing.
func (r *t10Rig) keys(t *testing.T) {
	t.Helper()
	for _, statement := range []string{
		`update projects set key = 'ARX' where key = 'ARC'`,
		`update components set project_key = 'OTH' where project_key = 'ARC' and id = 'queue'`,
	} {
		_, err := r.database.Pool.Exec(t.Context(), statement)
		if err == nil {
			t.Errorf("KEY PostgreSQL took %s", statement)
		} else {
			t.Logf("KEY %s: %v", statement, err)
		}
	}
	follow := migrateRead[string](t, r.database, `select coalesce(string_agg(conname, ', '), 'none') from pg_constraint where contype = 'f' and confupdtype <> 'a'
		and conrelid in ('public.components'::regclass, 'public.component_facts'::regclass, 'public.component_depends'::regclass)`)
	t.Logf("KEY foreign keys of the component tables that follow a change of a key: %s", follow)
	if follow != "none" {
		t.Errorf("KEY a change of a key reaches the component tables by %s", follow)
	}
}

type t10Load struct {
	stop    chan struct{}
	done    sync.WaitGroup
	mu      sync.Mutex
	longest map[string]time.Duration
	count   map[string]int
	wrote   map[string]int
	bad     []string
	phase   atomic.Value
}

func t10StartLoad(p *dispatchProcess, name string, calls [][3]string, statuses ...int) *t10Load {
	l := &t10Load{stop: make(chan struct{}), longest: map[string]time.Duration{}, count: map[string]int{}, wrote: map[string]int{}}
	l.phase.Store("before")
	l.add(p, name, calls, statuses...)
	return l
}

func (l *t10Load) add(p *dispatchProcess, name string, calls [][3]string, statuses ...int) {
	for _, call := range calls {
		l.done.Go(func() {
			imported := ""
			for turn := 0; ; turn++ {
				select {
				case <-l.stop:
					return
				default:
				}
				path, body := call[1], strings.ReplaceAll(call[2], "%d", fmt.Sprint(turn))
				began, phase := time.Now(), l.phase.Load().(string)
				answer, err := p.trySend(call[0], path, body, asUser(dispatchTestLogin))
				took := time.Since(began)
				key := fmt.Sprintf("%s | %s | %s %s", phase, name, call[0], path)
				l.mu.Lock()
				l.count[key]++
				l.longest[key] = max(l.longest[key], took)
				if err != nil {
					l.bad = append(l.bad, fmt.Sprintf("%s: %v", key, err))
				} else if !slices.Contains(statuses, answer.status) {
					l.bad = append(l.bad, fmt.Sprintf("%s: %s", key, answer))
				} else {
					l.count[fmt.Sprintf("%s -> %d", key, answer.status)]++
					if strings.HasSuffix(path, "/sync") && answer.status == http.StatusOK {
						var source struct {
							LastCommit *string `json:"last_commit"`
							LastError  *string `json:"last_error"`
						}
						if err := json.Unmarshal(answer.body, &source); err != nil || source.LastError != nil {
							l.bad = append(l.bad, fmt.Sprintf("%s: an import that failed: %s", key, answer))
						} else if source.LastCommit == nil {
							l.count[key+" -> 200, which a save beside it left with no commit"]++
						} else if *source.LastCommit != imported {
							imported = *source.LastCommit
							l.wrote[key]++
						}
					}
				}
				l.mu.Unlock()
				time.Sleep(15 * time.Millisecond)
			}
		})
	}
}

func (l *t10Load) end(t *testing.T, what string) (longest time.Duration, where string) {
	t.Helper()
	close(l.stop)
	l.done.Wait()
	keys := slices.Collect(maps.Keys(l.count))
	sort.Strings(keys)
	for _, key := range keys {
		if took, timed := l.longest[key]; timed {
			t.Logf("LOAD %s: %s: %d calls, longest %s", what, key, l.count[key], took.Round(time.Millisecond))
			if took > longest {
				longest, where = took, key
			}
		} else {
			t.Logf("LOAD %s: %s: %d", what, key, l.count[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(l.wrote)) {
		t.Logf("LOAD %s: %s: %d answers named another commit than the one before", what, key, l.wrote[key])
	}
	for index, line := range l.bad {
		if index < 20 {
			t.Errorf("LOAD %s: REFUSED %s", what, line)
		}
	}
	if len(l.bad) > 20 {
		t.Errorf("LOAD %s: %d calls more were refused", what, len(l.bad)-20)
	}
	return longest, where
}

func (r *t10Rig) moving(every time.Duration, commits ...string) (stop func()) {
	ended := make(chan struct{})
	var done sync.WaitGroup
	done.Go(func() {
		for turn := 0; ; turn++ {
			select {
			case <-ended:
				return
			case <-time.After(every):
				r.github.MoveHead(commits[turn%len(commits)])
			}
		}
	})
	return func() {
		close(ended)
		done.Wait()
	}
}

// marks runs the statement with which a build before v103 records a push during a read, then a save in Settings,
// and reads what the triggers of architecture_sources made of them. It leaves nothing behind.
func (r *t10Rig) marks(t *testing.T) string {
	t.Helper()
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var said string
	for _, step := range []struct{ name, statement string }{
		{"hold a read", `update architecture_sources set read_claim = 't10', read_claim_until = now() + interval '1 minute', read_owed_at = null,
			read_retry_at = null, read_marks = 10, answered_marks = 9, settings_saves = 5, succeeded_at = now() where lower(repo) = 'acme/infra'`},
		{"push", `update architecture_sources set succeeded_at = null where enabled and lower(repo) = 'acme/infra' and branch = 'main'`},
		{"save", `update architecture_sources set created_by = created_by where lower(repo) = 'acme/infra'`},
	} {
		tag, err := tx.Exec(t.Context(), step.statement)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("MARKS %s: %v, %v", step.name, tag, err)
			return said
		}
		var state string
		if err := tx.QueryRow(t.Context(), `select format('marks %s, answered %s, saves %s, owed %s, retry in %s, succeeded %s', read_marks, answered_marks,
			settings_saves, read_owed_at is not null, coalesce((read_retry_at - now())::text, 'none'), succeeded_at is not null)
			from architecture_sources where lower(repo) = 'acme/infra'`).Scan(&state); err != nil {
			t.Errorf("MARKS %s: %v", step.name, err)
			return said
		}
		said += step.name + ": " + state + "; "
	}
	return said
}

func t10Sources(path string) string { return "/api/v1/projects/" + t10Project + path }

func TestTester10SourcesAndComponents(t *testing.T) {
	t.Parallel()
	for _, earlier := range []struct {
		name string
		open func(*testing.T) previousBuild
	}{{"previous-release", openPreviousBuild}, {"rollback-floor", openRollbackFloorBuild}} {
		t.Run(earlier.name, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			t10Play(t, earlier.open(t))
		})
	}
}

func t10Play(t *testing.T, earlier previousBuild) {
	note := func(title, head, body string) string {
		return "---\ntitle: " + title + "\n" + head + "---\n" + body + "\n"
	}
	commits := map[string]map[string]string{}
	commit := func(files map[string]string) string {
		sha := fmt.Sprintf("%02x", len(commits)+16)
		sha = strings.Repeat(sha, 20)
		commits[sha] = files
		return sha
	}
	base := map[string]string{
		"platform.md": note("Platform", "", "The platform."),
		"store.md":    note("Store", "", "The store."),
		"gone.md":     note("Gone", "parent: platform\n", "It goes."),
		"blank.md":    note("Blank", "", "Nobody recorded its times."),
		"web.md":      note("Web", "parent: gone\ndepends_on: {platform: build, store: runtime}\n", "The web."),
	}
	with := func(from map[string]string, change map[string]string) map[string]string {
		files := maps.Clone(from)
		for name, text := range change {
			if text == "" {
				delete(files, name)
			} else {
				files[name] = text
			}
		}
		return files
	}
	first, sameByNew, sameByOld := commit(base), commit(base), commit(base)
	narrowed := with(base, map[string]string{
		"gone.md": "", "fresh.md": note("Fresh", "", "It is new."),
		"web.md": note("Web", "parent: platform\ndepends_on: {platform: runtime}\n", "The web."),
	})
	depsByNew := commit(narrowed)
	widened := with(base, map[string]string{
		"fresh.md": note("Fresh", "", "It is new."),
		"web.md":   note("Web", "parent: store\ndepends_on: {platform: build, fresh: build}\n", "The web."),
	})
	depsByOld, unchangedByNew := commit(widened), commit(widened)
	droppedByOld := commit(with(widened, map[string]string{"gone.md": ""}))
	backByNew := commit(widened)
	blankChanged := commit(with(widened, map[string]string{"blank.md": note("Blank, renamed", "paths: [internal/blank]\n", "Now it changes.")}))
	empty := commit(map[string]string{"platform.md": note("Platform", "", "The platform.")})
	full := commit(with(widened, map[string]string{"blank.md": note("Blank, renamed", "paths: [internal/blank]\n", "Now it changes.")}))
	aloneChange := commit(with(widened, map[string]string{"store.md": note("Store", "", "The older build alone wrote this.")}))
	infra := commit(map[string]string{"queue.md": note("Queue", "", "The queue.")})
	side := commit(map[string]string{"side.md": note("Side", "", "The side.")})
	controlByNew := commit(with(widened, map[string]string{"store.md": note("Store", "", "Control, by the new build.")}))

	github := githubtest.ServeArchitecture(t, first, commits)
	github.MoveHeadOf(t10Infra, infra)
	github.MoveHeadOf(t10Side, side)
	env := githubAppEnv(t, github.URL)
	b := unmigratedPair(t, earlier)
	release := openPreviousBuild(t)
	finishLaneMigrate(t, startLaneMigrate(t, release.executable(), b.databaseURL(t), release.path("web"), nil), 0)
	r := &t10Rig{twoBuilds: b, github: github, commits: commits}
	t.Logf("older build %s, schema first migrated by %s", earlier.commit, release.commit)

	previous := b.startPrevious(t, env)
	previous.createProject(t, t10Project, "Components")
	issue, _ := previous.createIssueIn(t, t10Project, "Attached to a component", "The spec.")
	for _, repo := range []string{t10Arch, t10Infra} {
		addComponentSource(t, previous, repo)
	}
	importComponents(t, previous, t10Arch, first)
	importComponents(t, previous, t10Infra, infra)
	spec := previous.send(t, http.MethodPut, t10Sources("/spec-sources/acme/specs"), `{"branch":"main"}`, asUser(dispatchTestLogin))
	if spec.status != http.StatusOK {
		t.Fatalf("the older build's spec source: %s", spec)
	}
	if _, err := b.database.Pool.Exec(t.Context(), `update component_facts set made_at = null, changed_at = null, digest = null where id = 'blank'`); err != nil {
		t.Fatal(err)
	}
	start := r.tree(t, previous)
	if start["web"].Deps != "platform:build,store:runtime" || start["blank"].Made != "none" || start["gone"].Made == "none" {
		t.Fatalf("the older build starts from %v", start)
	}

	marks := r.marks(t)
	stopMoving := r.moving(40*time.Millisecond, depsByNew, depsByOld, first)
	load := t10StartLoad(previous, "older", [][3]string{
		{http.MethodPost, componentSourcePathOf(t10Arch) + "/sync", ""},
		{http.MethodGet, t10Sources("/architecture"), ""},
		{http.MethodPost, "/api/v1/issues/" + issue + "/comments", `{"body":"Comment %d beside the migration."}`},
		{http.MethodPut, componentSourcePathOf(t10Side), `{"branch":"main"}`},
	}, http.StatusOK, http.StatusCreated)
	time.Sleep(3 * time.Second)
	load.phase.Store("migrating")
	began := time.Now()
	b.migrateLane(t, b.executable)
	t.Logf("the migrations of this build took %s", time.Since(began).Round(time.Millisecond))
	load.phase.Store("starting")
	current := b.startCurrent(t, env)
	time.Sleep(time.Second)
	stopMoving()
	longest, where := load.end(t, "while the migrations ran")
	posted := 0
	for key, wrote := range load.wrote {
		if strings.HasPrefix(key, "migrating") && wrote < 3 {
			t.Errorf("LOAD only %d imports stored another commit while the migrations ran: %s", wrote, key)
		}
	}
	if len(load.wrote) != 3 {
		t.Errorf("LOAD imports stored commits in the phases %v, want before, migrating and starting", load.wrote)
	}
	for key, calls := range load.count {
		if strings.HasSuffix(key, "/comments -> 201") {
			posted += calls
		}
	}
	if kept := migrateRead[int](t, b.database, `select count(*)::int from comments where body like 'Comment % beside the migration.'`); kept != posted || posted == 0 {
		t.Errorf("LOAD the older build answered 201 to %d comments, and %d are stored", posted, kept)
	} else {
		t.Logf("OK each of the %d comments posted beside the migration is stored", kept)
	}
	if now := r.marks(t); now != marks || !strings.Contains(marks, "push: marks 11") {
		t.Errorf("MARKS a push by an older build and a save leave %q, before the migration %q", now, marks)
	} else {
		t.Logf("OK a push by an older build during a read, and a save, leave the same marks as before the migration: %s", now)
	}
	t.Logf("LONGEST while the migrations ran: %s at %s", longest.Round(time.Millisecond), where)
	if longest > t10Limit {
		t.Errorf("a call took %s: %s", longest, where)
	}
	previous.call(t, http.MethodDelete, componentSourcePathOf(t10Side), "", http.StatusNoContent)

	after := r.both(t, "after the migration, before any other import")
	for _, id := range []string{"platform", "store", "blank", "queue"} {
		if after[id] != start[id] {
			t.Errorf("the migration, or an import beside it, moved %s, which no import changed: from %v to %v", id, start[id], after[id])
		}
	}
	if after["web"].Made != start["web"].Made || after["web"].Changed <= start["web"].Changed {
		t.Errorf("web, which the imports beside the migration changed, has %v, want it made as in %v and changed later", after["web"], start["web"])
	}
	r.importAt(t, previous, first)
	start = r.both(t, "after the migration, at the first commit again")

	r.importAt(t, current, sameByNew)
	held := r.both(t, "after the new build imported the same files")
	if !maps.Equal(held, start) {
		t.Fatalf("an unchanged import by the new build moved a value\nbefore %v\nafter  %v", start, held)
	}
	r.importAt(t, previous, sameByOld)
	held = r.both(t, "after the older build imported the same files")
	if !maps.Equal(held, start) {
		t.Fatalf("an unchanged import by the older build moved a value\nbefore %v\nafter  %v", start, held)
	}

	expect := func(when string, before, got map[string]t10Component, same []string, moved []string, fresh []string, absent []string, webDeps, webParent string) {
		t.Helper()
		for _, id := range same {
			if got[id] != before[id] {
				t.Errorf("%s: %s moved from %v to %v", when, id, before[id], got[id])
			}
		}
		for _, id := range moved {
			if got[id].Made != before[id].Made || got[id].Changed <= before[id].Changed {
				t.Errorf("%s: %s has %v, want it made as in %v and changed later", when, id, got[id], before[id])
			}
		}
		for _, id := range fresh {
			if got[id].Made == "none" || got[id].Made != got[id].Changed || got[id].Made <= before["platform"].Made {
				t.Errorf("%s: %s has %v, want one new time for both", when, id, got[id])
			}
			if old, was := before[id]; was && old.Made == got[id].Made {
				t.Errorf("%s: %s took its old time %v back", when, id, old)
			}
		}
		for _, id := range absent {
			if _, there := got[id]; there {
				t.Errorf("%s: %s is still there", when, id)
			}
		}
		if got["web"].Deps != webDeps || got["web"].Parent != webParent {
			t.Errorf("%s: web has dependencies %q and parent %q, want %q and %q", when, got["web"].Deps, got["web"].Parent, webDeps, webParent)
		}
	}
	origin := start
	r.importAt(t, current, depsByNew)
	got := r.both(t, "after the new build dropped a dependency, changed a kind and dropped a component")
	expect("new build, narrowed", held, got, []string{"platform", "store", "blank", "queue"}, []string{"web"}, []string{"fresh"}, []string{"gone"}, "platform:runtime", "platform")
	held = got
	r.importAt(t, previous, depsByOld)
	got = r.both(t, "after the older build changed the dependencies and brought the component back")
	withGone := maps.Clone(held)
	withGone["gone"] = origin["gone"]
	expect("older build, widened", withGone, got, []string{"platform", "store", "blank", "queue", "fresh"}, []string{"web"}, []string{"gone"}, nil, "fresh:build,platform:build", "store")
	held = got
	r.importAt(t, current, unchangedByNew)
	if got = r.both(t, "after the new build imported the older build's files again"); !maps.Equal(got, held) {
		t.Errorf("an unchanged import by the new build moved a value of the older build\nbefore %v\nafter  %v", held, got)
	}
	r.importAt(t, previous, droppedByOld)
	got = r.both(t, "after the older build dropped a component")
	expect("older build, dropped", held, got, []string{"platform", "store", "blank", "queue", "fresh", "web"}, nil, nil, []string{"gone"}, "fresh:build,platform:build", "store")
	dropped := held
	r.importAt(t, current, backByNew)
	got = r.both(t, "after the new build brought it back")
	expect("new build, back", dropped, got, []string{"platform", "store", "blank", "queue", "fresh", "web"}, nil, []string{"gone"}, nil, "fresh:build,platform:build", "store")
	held = got
	r.importAt(t, current, blankChanged)
	got = r.both(t, "after the new build changed the component without times")
	if got["blank"].Made != "none" || got["blank"].Changed == "none" {
		t.Errorf("blank has %v, want no time at which it was made and a new time of its change", got["blank"])
	}
	expect("new build, blank changed", held, got, []string{"platform", "store", "queue", "fresh", "web", "gone"}, nil, nil, nil, "fresh:build,platform:build", "store")
	held = got

	current.createProject(t, "OTH", "Another project")
	r.keys(t)
	r.both(t, "after the refused changes of a key")
	t10Clients(t, r, previous, current)
	t10Routes(t, r, previous, current)
	t10Events(t, r, previous, current)
	t10ReadOnly(t, r, previous, current)

	platform := held["platform"]
	race := t10StartLoad(previous, "older", [][3]string{
		{http.MethodPost, componentSourcePathOf(t10Arch) + "/sync", ""},
		{http.MethodPost, componentSourcePathOf(t10Infra) + "/sync", ""},
		{http.MethodPut, componentSourcePathOf(t10Infra), `{"branch":"main"}`},
		{http.MethodDelete, componentSourcePathOf(t10Infra), ""},
	}, http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	race.add(current, "newer", [][3]string{
		{http.MethodPost, componentSourcePathOf(t10Arch) + "/sync", ""},
		{http.MethodPost, componentSourcePathOf(t10Infra) + "/sync", ""},
		{http.MethodPut, componentSourcePathOf(t10Infra), `{"branch":"main"}`},
		{http.MethodDelete, componentSourcePathOf(t10Infra), ""},
	}, http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	race.phase.Store("both")
	until := time.Now().Add(20 * time.Second)
	for turn := 0; time.Now().Before(until); turn++ {
		github.MoveHead([]string{empty, full, depsByNew, droppedByOld}[turn%4])
		time.Sleep(120 * time.Millisecond)
	}
	longest, where = race.end(t, "while both builds imported and removed")
	t.Logf("LONGEST while both builds imported and removed: %s at %s", longest.Round(time.Millisecond), where)
	if longest > t10Limit {
		t.Errorf("a call took %s: %s", longest, where)
	}
	t10Problems(t, b, previous, current)
	r.both(t, "right after the race, before any other import")
	addComponentSource(t, current, t10Infra)
	importComponents(t, current, t10Infra, infra)
	r.importAt(t, current, full)
	held = r.both(t, "after the race")
	if held["platform"].Made != platform.Made || held["platform"].Changed != platform.Changed {
		t.Errorf("the race moved the times of platform, which no import changed: from %v to %v", platform, held["platform"])
	}
	if held["web"].Deps != "fresh:build,platform:build" {
		t.Errorf("after the race web has the dependencies %q", held["web"].Deps)
	}
	for _, turn := range []struct{ remover, adder *dispatchProcess }{{previous, current}, {current, previous}} {
		when := "after the " + b.buildName(turn.remover) + " removed a source"
		turn.remover.call(t, http.MethodDelete, componentSourcePathOf(t10Infra), "", http.StatusNoContent)
		got := r.both(t, when)
		if _, there := got["queue"]; there || len(got) != len(held)-1 {
			t.Errorf("%s: the builds read %v, want %v without queue", when, got, held)
		}
		addComponentSource(t, turn.adder, t10Infra)
		importComponents(t, turn.adder, t10Infra, infra)
		got = r.both(t, "after the "+b.buildName(turn.adder)+" added it again")
		for id, was := range held {
			if id == "queue" && (got[id].Made <= was.Made || got[id].Made != got[id].Changed) || id != "queue" && got[id] != was {
				t.Errorf("%s and the other added it again: %s has %v, before %v", when, id, got[id], was)
			}
		}
		held = got
	}

	stop(t, previous, current)
	previous = b.startPrevious(t, env)
	if alone := r.tree(t, previous); !maps.Equal(alone, held) {
		t.Errorf("the older build alone reads %v, want %v", alone, held)
	}
	r.importAt(t, previous, aloneChange)
	alone := r.tree(t, previous)
	expect("older build alone", held, alone, []string{"platform", "queue", "fresh", "web", "gone"}, []string{"store", "blank"}, nil, nil, "fresh:build,platform:build", "store")
	if spec := previous.send(t, http.MethodGet, t10Sources("/spec-sources"), "", asUser(dispatchTestLogin)); spec.status != http.StatusOK || !strings.Contains(string(spec.body), "acme/specs") {
		t.Errorf("the older build alone reads its spec source: %s", spec)
	}
	current = b.startCurrent(t, env)
	if again := r.both(t, "after the newer build came back"); !maps.Equal(again, alone) {
		t.Errorf("the newer build, back again, reads %v, want %v", again, alone)
	}

	if _, err := b.database.Pool.Exec(t.Context(), `
		drop trigger components_take_facts on components; drop trigger components_mirror_facts on components;
		drop trigger components_drop_facts on components; drop trigger component_facts_mirror on component_facts`); err != nil {
		t.Fatal(err)
	}
	r.importAt(t, current, controlByNew)
	older, newer := r.tree(t, previous), r.tree(t, current)
	if older["store"].Changed == newer["store"].Changed || r.apart(t) == 0 {
		t.Errorf("CONTROL without the triggers: both builds still read %v for store, so this test could not fail", newer["store"])
	}
	t.Logf("CONTROL without the triggers: the older build misses the new build's time: older %v, newer %v, %d rows differ", older["store"], newer["store"], r.apart(t))
	r.importAt(t, previous, sameByOld)
	newer = r.tree(t, current)
	if newer["store"].Made != "none" {
		t.Errorf("CONTROL without the triggers: the new build still reads %v after the older build's import", newer["store"])
	}
	t.Logf("CONTROL without the triggers: after the older build's import the new build reads %v", newer["store"])
}

func componentSourcePathOf(repo string) string { return t10Sources("/architecture-sources/" + repo) }

func t10Mint(t *testing.T, r *t10Rig, minter *dispatchProcess, scopes ...string) string {
	t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	answer := minter.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
		jsonBody(t, map[string]any{"name": "t10 " + strings.Join(scopes, " ") + " " + r.buildName(minter), "scopes": scopes}), http.StatusCreated)
	if err := json.Unmarshal(answer, &minted); err != nil || minted.Token == "" {
		t.Fatalf("decode the minted token: %v", err)
	}
	return minted.Token
}

func t10Clients(t *testing.T, r *t10Rig, previous, current *dispatchProcess) {
	t.Helper()
	token := t10Mint(t, r, previous, model.ScopePerson, model.ScopeSettings)
	for _, side := range []struct {
		cli    cliBuild
		server *dispatchProcess
		gone   bool
	}{{r.previousCLI(), current, false}, {r.currentCLI(t), previous, true}, {r.currentCLI(t), current, true}} {
		home := t.TempDir()
		refused := 1
		if side.gone {
			refused = 2
		}
		for _, call := range []struct {
			args string
			code int
			says string
		}{
			{"config set architecture-sources/acme/side main", 0, ""},
			{"config get architecture-sources", 0, "acme/side"},
			{"architecture-source --action list", 0, "acme/side"},
			{"config list", 0, "acme/side"},
			{"config unset architecture-sources/acme/side", 0, ""},
			{"architecture-source --action list", 0, "acme/arch"},
			{"spec-source --action list", refused, ""},
			{"config set spec-sources/acme/specs main", refused, ""},
			{"config get spec-sources", refused, ""},
			{"config unset spec-sources/acme/specs", refused, ""},
		} {
			args := append(strings.Fields(call.args), "--project", t10Project)
			cmd := exec.CommandContext(t.Context(), side.cli.program(t), append(slices.Clone(side.cli.argv[1:]), args...)...)
			cmd.Dir = home
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DISPATCH_STATE_DIR=" + home,
				"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=t10-cli", "DISPATCH_URL=" + side.server.url(""), "DISPATCH_TOKEN=" + token}
			output, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil {
				t.Fatalf("CLI run %s: %v", call.args, err)
			}
			code, text := cmd.ProcessState.ExitCode(), string(output)
			shown := text
			if len(shown) > 6000 {
				shown = shown[:6000] + "…"
			}
			name := fmt.Sprintf("CLI %s against the %s: dispatch %s", side.cli.name, r.buildName(side.server), call.args)
			t.Logf("%s: exit %d\n%s", name, code, shown)
			if code != call.code || !strings.Contains(text, call.says) {
				t.Errorf("%s: exit %d, want %d and an answer that names %q", name, code, call.code, call.says)
			}
			if strings.Contains(call.args, "config") && strings.Contains(call.args, "spec-sources") && side.gone && !strings.Contains(text, "Unknown setting") {
				t.Errorf("%s: the refusal does not say that the setting is unknown", name)
			}
			if strings.Contains(call.args, "spec-source") && !side.gone && !strings.Contains(text, "API_V1_ENDED") && !strings.Contains(text, "API_ROUTE_ENDED") {
				t.Errorf("%s: the refusal does not say that the route ended", name)
			}
			if call.args == "config list" && side.gone && strings.Contains(text, "spec-sources") {
				t.Errorf("%s: it still lists the setting spec-sources", name)
			}
			if call.args == "spec-source --action list" && side.gone &&
				(!strings.Contains(text, "No project has a spec source") || !strings.Contains(text, "dispatch architecture-source")) {
				t.Errorf("%s: the refusal does not say that no project has a spec source and name dispatch architecture-source", name)
			}
		}
	}
}

func t10Routes(t *testing.T, r *t10Rig, previous, current *dispatchProcess) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		for _, call := range [][3]string{
			{http.MethodGet, "/spec-sources", ""},
			{http.MethodPut, "/spec-sources/acme/specs", `{"branch":"main"}`},
			{http.MethodDelete, "/spec-sources/acme/specs", ""},
		} {
			path := "/api/" + version + "/projects/" + t10Project + call[1]
			answer := current.send(t, call[0], path, call[2], asUser(dispatchTestLogin))
			t.Logf("ROUTE new build %s %s: %s", call[0], path, answer)
			if answer.status != http.StatusGone {
				t.Errorf("ROUTE new build %s %s answers %d, want 410", call[0], path, answer.status)
			}
		}
	}
	if answer := previous.send(t, http.MethodGet, t10Sources("/spec-sources"), "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || !strings.Contains(string(answer.body), "acme/specs") {
		t.Errorf("ROUTE the older build reads its spec source beside the new one: %s", answer)
	}
}

func t10ReadOnly(t *testing.T, r *t10Rig, previous, current *dispatchProcess) {
	t.Helper()
	before := r.both(t, "before the read-only token")
	for _, minter := range []*dispatchProcess{previous, current} {
		bearer := http.Header{"Authorization": {"Bearer " + t10Mint(t, r, minter, model.ScopeRead, model.ScopePerson)}}
		for _, p := range []*dispatchProcess{previous, current} {
			if read := p.send(t, http.MethodGet, t10Sources("/architecture-sources"), "", bearer); read.status != http.StatusOK {
				t.Errorf("READONLY the %s answers a read of the sources %s, want 200", r.buildName(p), read)
			}
			for _, call := range [][3]string{
				{http.MethodPost, componentSourcePathOf(t10Arch) + "/sync", ""},
				{http.MethodPut, componentSourcePathOf(t10Side), `{"branch":"main"}`},
				{http.MethodDelete, componentSourcePathOf(t10Arch), ""},
			} {
				write := p.send(t, call[0], call[1], call[2], bearer)
				t.Logf("READONLY the %s, token of the %s: %s %s: %s", r.buildName(p), r.buildName(minter), call[0], call[1], write)
				if write.status != http.StatusForbidden {
					t.Errorf("READONLY the %s answers %s %s %s, want 403", r.buildName(p), call[0], call[1], write)
				}
			}
		}
	}
	if after := r.both(t, "after the read-only token"); !maps.Equal(after, before) {
		t.Errorf("READONLY a refused write moved the components from %v to %v", before, after)
	}
	var sources []struct {
		Repo string `json:"repo"`
	}
	getJSON(t, current, t10Sources("/architecture-sources"), &sources)
	if len(sources) != 2 {
		t.Errorf("READONLY the project has the sources %v, want %s and %s", sources, t10Arch, t10Infra)
	}
}

func t10Events(t *testing.T, r *t10Rig, previous, current *dispatchProcess) {
	t.Helper()
	current.call(t, http.MethodPut, componentSourcePathOf(t10Side), `{"branch":"main"}`, http.StatusOK)
	current.call(t, http.MethodDelete, componentSourcePathOf(t10Side), "", http.StatusNoContent)
	shapes := map[string]map[string]int{}
	held := map[string]int{}
	type stored struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	for _, p := range []*dispatchProcess{previous, current} {
		var events []stored
		for after := int64(0); ; after = events[len(events)-1].ID {
			var page []stored
			getJSON(t, p, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), &page)
			if len(page) == 0 {
				break
			}
			events = append(events, page...)
		}
		t.Logf("EVENT the %s lists %d events", r.buildName(p), len(events))
		held[r.buildName(p)] = len(events)
		for _, event := range events {
			if event.Type != "settings.architecture_source.updated" && event.Type != "settings.spec_source.updated" {
				continue
			}
			var payload struct {
				Source map[string]json.RawMessage `json:"source"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.Source == nil {
				t.Errorf("EVENT the %s reads event %d %s as %s", r.buildName(p), event.ID, event.Type, event.Payload)
				continue
			}
			key := event.Type + " without enabled"
			if value, has := payload.Source["enabled"]; has {
				key = event.Type + " with enabled=" + string(value)
			}
			if shapes[r.buildName(p)] == nil {
				shapes[r.buildName(p)] = map[string]int{}
			}
			shapes[r.buildName(p)][key]++
		}
	}
	t.Logf("EVENT shapes as each build reads them: %v", shapes)
	if held[r.previousName()] != held[r.currentName()] {
		t.Errorf("EVENT the builds list %v events, want the same number", held)
	}
	newest := shapes[r.currentName()]
	if newest["settings.architecture_source.updated with enabled=true"] == 0 || newest["settings.architecture_source.updated without enabled"] == 0 ||
		newest["settings.spec_source.updated with enabled=true"] == 0 {
		t.Errorf("EVENT the new build reads %v, want each of the three stored shapes", newest)
	}
}
