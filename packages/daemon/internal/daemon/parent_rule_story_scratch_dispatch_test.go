package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type ruleTrees struct{ a, b, c, p, q, r, n, m, k, v, w, g, h, s, t, s2, t2 string }

func (tr ruleTrees) keys() []string {
	return []string{tr.c, tr.b, tr.a, tr.p, tr.q, tr.r, tr.n, tr.m, tr.k, tr.v, tr.w, tr.g, tr.h, tr.s, tr.t, tr.s2, tr.t2}
}

func (tr ruleTrees) planted(held bool) map[string]treeWant {
	want := map[string]treeWant{
		tr.a: {"done", ""}, tr.b: {"done", tr.a}, tr.c: {"done", tr.b},
		tr.p: {"in_progress", ""}, tr.q: {"in_progress", tr.p}, tr.r: {"backlog", tr.p},
		tr.n: {"triage", ""}, tr.m: {"done", tr.n}, tr.k: {"done", tr.m},
		tr.v: {"in_progress", ""}, tr.w: {"in_progress", tr.v},
		tr.g: {"in_progress", ""}, tr.h: {"in_progress", tr.g},
		tr.s: {"done", ""}, tr.t: {"done", tr.s},
		tr.s2: {"in_progress", ""}, tr.t2: {"in_progress", tr.s2},
	}
	if held {
		want[tr.p], want[tr.q] = treeWant{"backlog", ""}, treeWant{"todo", tr.p}
	}
	return want
}

func (s *treeStory) plantRuleTrees(held bool) (ruleTrees, error) {
	var tr ruleTrees
	var failed error
	file := func(into *string, project, title, parent string, labels ...string) {
		if failed != nil {
			return
		}
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		if len(labels) > 0 {
			body["labels"] = labels
		}
		status, answer, err := s.send(asThePerson, project, http.MethodPost, "/api/v1/issues", body)
		var created storyIssue
		switch {
		case err != nil:
			failed = err
		case status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "":
			failed = fmt.Errorf("create %q under %q: status=%d body=%.600s", title, parent, status, answer)
		default:
			*into = created.Key
		}
	}
	move := func(key, status string) {
		if failed != nil {
			return
		}
		code, answer, err := s.send(asThePerson, "", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": status})
		switch {
		case err != nil:
			failed = err
		case code != http.StatusOK:
			failed = fmt.Errorf("move %s to %s: status=%d body=%.600s", key, status, code, answer)
		}
	}
	listed, unlisted := s.listed, s.unlisted
	file(&tr.a, listed, "A: a closed root", "")
	file(&tr.b, listed, "B: a closed child of A", tr.a)
	file(&tr.c, listed, "C: a closed child of B", tr.b)
	file(&tr.p, listed, "Parent of two open children", "", "legion")
	file(&tr.q, listed, "Q: a child of P in work", tr.p)
	file(&tr.r, listed, "R: a child of P on the backlog", tr.p)
	file(&tr.n, listed, "N: a root in triage", "")
	file(&tr.m, listed, "M: a closed child of N", tr.n)
	file(&tr.k, listed, "K: a closed child of M", tr.m)
	file(&tr.v, unlisted, "V: a parent in work of the unlisted project", "", "legion")
	file(&tr.w, unlisted, "W: a child in work of V", tr.v)
	file(&tr.g, listed, "G: a listed parent in work over an unlisted child", "")
	file(&tr.h, unlisted, "H: an unlisted child in work of G", tr.g)
	file(&tr.s, unlisted, "S: an unlisted closed root over a listed child", "")
	file(&tr.t, listed, "T: a listed closed child of S", tr.s)
	file(&tr.s2, unlisted, "S2: an unlisted parent in work over a listed child", "")
	file(&tr.t2, listed, "T2: a listed child in work of S2", tr.s2)
	for _, step := range [][2]string{{tr.c, "done"}, {tr.b, "done"}, {tr.a, "done"}, {tr.k, "done"}, {tr.m, "done"},
		{tr.r, "backlog"}, {tr.w, "in_progress"}, {tr.v, "in_progress"}, {tr.h, "in_progress"}, {tr.g, "in_progress"},
		{tr.t, "done"}, {tr.s, "done"}, {tr.t2, "in_progress"}, {tr.s2, "in_progress"}} {
		move(step[0], step[1])
	}
	if held {
		move(tr.q, "todo")
		move(tr.p, "backlog")
	} else {
		move(tr.q, "in_progress")
		move(tr.p, "in_progress")
	}
	return tr, failed
}

func (s *treeStory) plantRuleCopies(count int, held bool) []ruleTrees {
	s.t.Helper()
	copies, failures := make([]ruleTrees, count), make([]error, count)
	gate := make(chan struct{}, 16)
	var planting sync.WaitGroup
	for i := range count {
		planting.Go(func() {
			gate <- struct{}{}
			defer func() { <-gate }()
			copies[i], failures[i] = s.plantRuleTrees(held)
		})
	}
	planting.Wait()
	for _, err := range failures {
		if err != nil {
			s.t.Fatalf("plant a copy of the trees: %v", err)
		}
	}
	return copies
}

func (s *treeStory) readAll(keys []string) map[string]storyIssue {
	s.t.Helper()
	read, failures := make([]storyIssue, len(keys)), make([]error, len(keys))
	var reading sync.WaitGroup
	for i, key := range keys {
		reading.Go(func() {
			status, answer, err := s.send(asThePerson, "", http.MethodGet, "/api/v1/issues/"+key, nil)
			switch {
			case err != nil:
				failures[i] = err
			case status != http.StatusOK || json.Unmarshal(answer, &read[i]) != nil:
				failures[i] = fmt.Errorf("read %s: status=%d body=%.600s", key, status, answer)
			}
		})
	}
	reading.Wait()
	issues := map[string]storyIssue{}
	for i, key := range keys {
		if failures[i] != nil {
			s.t.Fatalf("read the trees: %v", failures[i])
		}
		issues[key] = read[i]
	}
	return issues
}

func (s *treeStory) requireTrees(what string, tr ruleTrees, want map[string]treeWant, extra ...string) {
	s.t.Helper()
	order := append(tr.keys(), extra...)
	read := s.readAll(order)
	for _, key := range order {
		got, wanted := read[key], want[key]
		if got.Status != wanted.status || got.parent() != wanted.parent {
			s.t.Errorf("%s is %s under %q, want %s under %q (%s)", key, got.Status, got.parent(), wanted.status, wanted.parent, what)
		}
	}
}

func (s *treeStory) fingerprintOf(keys []string) string {
	s.t.Helper()
	var print string
	if err := s.db.QueryRow(s.t.Context(), `
		select coalesce(string_agg(concat_ws('|', key, status, parent_key, closed_at, last_seq, updated_at), E'\n' order by key), '') ||
			E'\nevents ' || (select coalesce(max(id), 0) from events where issue_key = any($1))
		from issues where key = any($1)`, keys).Scan(&print); err != nil {
		s.t.Fatalf("read the issues %v: %v", keys, err)
	}
	return print
}

func keyProject(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

func (s *treeStory) requireConflict(request string, status int, answer []byte, names ...string) {
	s.t.Helper()
	slices.Sort(names)
	got, err := treeRefusalOf(answer)
	if status != http.StatusConflict || err != nil || got.Code != "PARENT_STATUS_CONFLICT" || !slices.Equal(got.names(), names) {
		s.t.Errorf("%s: status=%d body=%s, want 409 PARENT_STATUS_CONFLICT naming %v", request, status, answer, names)
	}
}

func (s *treeStory) requireWaysOn(request string, answer []byte, closed string) {
	s.t.Helper()
	got, _ := treeRefusalOf(answer)
	text := strings.ToLower(got.Error)
	if !strings.Contains(text, "reopen "+strings.ToLower(closed)) || !strings.Contains(text, "parent or none") && !strings.Contains(text, "another parent") {
		s.t.Errorf("%s: the refusal %q names no way on past %s: reopen it first, or file the issue under another parent", request, got.Error, closed)
	}
}

// TestTheParentStatusRuleHoldsForEachWriterOverEachTreeAndClosesAReopenedTreeBottomUp writes to the real Dispatch
// process, whose parent-status rule lists one project, over trees of issues made through its API. Each write is
// sent once as a person and once as the project's controller, each time on a fresh copy of the trees, and every
// issue of the copy and its link are read after it. A close of a parent over open children is refused naming them;
// a close in the unlisted project is taken; a create or a move under a closed parent is refused naming it with the
// ways on; a parent's move to the backlog is taken and changes no child, and a child under a parent on the backlog
// moves; a child's reopen moves its closed ancestors to in_progress in one transaction, and the same reopen that
// fails after the write of one ancestor changes nothing; across the two projects the rule follows the parent's
// project. A worker of either project cannot close a Legion-run issue. On one copy, listing the second project and
// starting Dispatch again reopens its closed parents over open children and keeps each link. On the reopened tree,
// the daemon's verified closes then come bottom-up: no ancestor closes while a child below it is open or while its
// own check has no pass, and each ancestor's status writes since the reopen are the rule's reopen and its close.
func TestTheParentStatusRuleHoldsForEachWriterOverEachTreeAndClosesAReopenedTreeBottomUp(t *testing.T) {
	t.Parallel()
	s := newTreeStory(t, "LEGION", "OTHR", scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	dispatchCall(t, s.board.base, http.MethodPatch, "/api/v2/projects/"+s.unlisted, map[string]any{"proven_sessions": true}, nil)
	dispatchCall(t, s.board.base, http.MethodPatch, "/api/v2/projects/"+s.listed, map[string]any{"default_repository": "acme/widgets", "proven_sessions": true}, nil)
	s.list(s.listed)
	writers := []treeWriter{asThePerson, asTheController}
	const writes = 12
	copies := s.plantRuleCopies(len(writers)*writes+3, false)
	next := func() ruleTrees {
		tr := copies[0]
		copies = copies[1:]
		return tr
	}

	for n, tc := range []struct{ target func(ruleTrees) string }{{func(tr ruleTrees) string { return tr.p }}, {func(tr ruleTrees) string { return tr.v }}} {
		tr := next()
		t.Run(fmt.Sprintf("write %d as a worker", n+1), func(t *testing.T) {
			s := s.on(t)
			target := tc.target(tr)
			request, status, answer := s.sendAs(asAWorker, http.MethodPatch, "/api/v2/issues/"+target, map[string]any{"status": "done"})
			if status/100 == 2 || target == tr.v && status != http.StatusForbidden {
				t.Errorf("the worker's %s: status=%d body=%s, want it refused, 403 where no other rule refuses it", request, status, answer)
			}
			s.requireTrees("after the worker's close of "+target, tr, tr.planted(false))
		})
	}

	var reopened ruleTrees
	var reopenedAfter int64
	for _, writer := range writers {
		tr := next()
		t.Run(fmt.Sprintf("write 1 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.p, map[string]any{"status": "done"})
			if got, err := treeRefusalOf(answer); status != http.StatusConflict || err != nil || got.Code != "PARENT_STATUS_CONFLICT" || !slices.Equal(got.names(), sorted(tr.q, tr.r)) {
				t.Errorf("PATCH /api/v2/issues/%s: status=%d body=%s (%s as the %s), want 409 naming %s and %s", tr.p, status, answer, request, writer, tr.q, tr.r)
			}
			s.requireTrees("write 1 as the "+string(writer), tr, tr.planted(false))
		})

		tr = next()
		t.Run(fmt.Sprintf("write 2 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.v, map[string]any{"status": "done"})
			want := tr.planted(false)
			if status != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
			} else {
				want[tr.v] = treeWant{"done", ""}
			}
			s.requireTrees("write 2 as the "+string(writer), tr, want)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 3 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": s.listed, "title": "An open issue filed under the closed B", "parent": tr.b, "force": true})
			s.requireConflict(request+" as the "+string(writer), status, answer, tr.b)
			s.requireWaysOn(request, answer, tr.b)
			s.requireTrees("write 3 as the "+string(writer), tr, tr.planted(false))
			if children := s.children(tr.b); !slices.Equal(children, []string{tr.c}) {
				t.Errorf("after write 3 as the %s %s holds the children %v, want %s alone", writer, tr.b, children, tr.c)
			}
		})

		tr = next()
		t.Run(fmt.Sprintf("write 4 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.q, map[string]any{"parent": tr.b})
			s.requireConflict(request+" as the "+string(writer), status, answer, tr.b)
			s.requireWaysOn(request, answer, tr.b)
			s.requireTrees("write 4 as the "+string(writer), tr, tr.planted(false))
		})

		tr = next()
		t.Run(fmt.Sprintf("write 5 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			_, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.p, map[string]any{"status": "backlog"})
			want := tr.planted(false)
			if status != http.StatusOK {
				t.Errorf("%s to backlog over children in work: status=%d body=%s (as the %s)", tr.p, status, answer, writer)
			} else {
				want[tr.p] = treeWant{"backlog", ""}
			}
			s.requireTrees("write 5 as the "+string(writer), tr, want)
		})

		t.Run(fmt.Sprintf("write 6 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			tr := s.plantRuleCopies(1, true)[0]
			s.requireTrees("the fixture of write 6", tr, tr.planted(true))
			_, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.q, map[string]any{"status": "backlog"})
			want := tr.planted(true)
			if status != http.StatusOK {
				t.Errorf("%s map[status:backlog] under the held %s: status=%d body=%s (as the %s)", tr.q, tr.p, status, answer, writer)
			} else {
				want[tr.q] = treeWant{"backlog", tr.p}
			}
			s.requireTrees("write 6 as the "+string(writer), tr, want)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 7 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			before := s.lastEvent()
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.c, map[string]any{"status": "todo"})
			if status != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
			}
			want := tr.planted(false)
			want[tr.c], want[tr.b], want[tr.a] = treeWant{"todo", tr.b}, treeWant{"in_progress", tr.a}, treeWant{"in_progress", ""}
			s.requireTrees("write 7 as the "+string(writer), tr, want)
			if writer == asThePerson {
				reopened, reopenedAfter = tr, before
			}
		})

		tr = next()
		t.Run(fmt.Sprintf("write 8 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			checkFailedReopen(t, s, writer, tr, s.sendAs)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 9 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.k, map[string]any{"status": "todo"})
			if status != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
			}
			want := tr.planted(false)
			want[tr.k], want[tr.m] = treeWant{"todo", tr.m}, treeWant{"in_progress", tr.n}
			s.requireTrees("write 9 as the "+string(writer), tr, want)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 10 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.g, map[string]any{"status": "done"})
			s.requireConflict(request+" as the "+string(writer), status, answer, tr.h)
			s.requireTrees("write 10 as the "+string(writer), tr, tr.planted(false))
		})

		tr = next()
		t.Run(fmt.Sprintf("write 11 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.s2, map[string]any{"status": "done"})
			want := tr.planted(false)
			if status != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
			} else {
				want[tr.s2] = treeWant{"done", ""}
			}
			s.requireTrees("write 11 as the "+string(writer), tr, want)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 12 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPatch, "/api/v2/issues/"+tr.t, map[string]any{"status": "todo"})
			if status != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
			}
			want := tr.planted(false)
			want[tr.t] = treeWant{"todo", tr.s}
			s.requireTrees("write 12 as the "+string(writer), tr, want)
		})

		tr = next()
		t.Run(fmt.Sprintf("write 13 as the %s", writer), func(t *testing.T) {
			s := s.on(t)
			request, status, answer := s.sendAs(writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": s.listed, "title": "A new listed issue under the closed unlisted S", "parent": tr.s, "force": true})
			want := tr.planted(false)
			var filed storyIssue
			if status != http.StatusCreated || json.Unmarshal(answer, &filed) != nil || filed.Key == "" {
				t.Errorf("%s: status=%d body=%s, want it taken (as the %s)", request, status, answer, writer)
				s.requireTrees("write 13 as the "+string(writer), tr, want)
			} else {
				want[filed.Key] = treeWant{"triage", tr.s}
				s.requireTrees("write 13 as the "+string(writer), tr, want, filed.Key)
			}
		})
	}

	t.Run("the reopened tree closes bottom-up", func(t *testing.T) {
		checkBottomUpCloses(t, s.on(t), reopened, reopenedAfter)
	})

	tr := next()
	t.Run("write 14 on one copy", func(t *testing.T) {
		s := s.on(t)
		for _, write := range []struct {
			method, path string
			body         map[string]any
			want         int
		}{
			{http.MethodPatch, "/api/v2/issues/" + tr.v, map[string]any{"status": "done"}, http.StatusOK},
			{http.MethodPatch, "/api/v2/issues/" + tr.t, map[string]any{"status": "todo"}, http.StatusOK},
			{http.MethodPost, "/api/v1/issues", map[string]any{"project": s.listed, "title": "A new listed issue under S before the restart", "parent": tr.s, "force": true}, http.StatusCreated},
		} {
			if request, status, answer := s.sendAs(asThePerson, write.method, write.path, write.body); status != write.want {
				t.Fatalf("%s before the restart: status=%d body=%s, want %d", request, status, answer, write.want)
			}
		}
		filed := s.children(tr.s)
		filed = slices.DeleteFunc(filed, func(key string) bool { return key == tr.t })
		if len(filed) != 1 {
			t.Fatalf("%s holds %v besides %s, want the one issue filed under it", tr.s, filed, tr.t)
		}
		want := tr.planted(false)
		want[tr.v], want[tr.t], want[filed[0]] = treeWant{"done", ""}, treeWant{"todo", tr.s}, treeWant{"triage", tr.s}
		s.requireTrees("writes 2, 12 and 13 on one copy", tr, want, filed[0])
		s.list(s.listed, s.unlisted)
		want[tr.v], want[tr.s] = treeWant{"in_progress", ""}, treeWant{"in_progress", ""}
		s.requireTrees("the start that lists "+s.unlisted, tr, want, filed[0])

	})
}

func (s *treeStory) on(t *testing.T) *treeStory {
	on := *s
	on.t = t
	return &on
}

func (s *treeStory) sendAs(writer treeWriter, method, path string, body map[string]any) (string, int, []byte) {
	s.t.Helper()
	target := strings.TrimPrefix(strings.TrimPrefix(path, "/api/v2/issues/"), "/api/v1/issues/")
	project := keyProject(target)
	if project == "" || strings.HasPrefix(path, "/api/v1/issues") && method == http.MethodPost {
		project, _ = body["project"].(string)
	}
	status, answer := s.call(writer, project, method, path, body)
	shown := body
	if method == http.MethodPost {
		shown = map[string]any{"parent": body["parent"]}
	}
	return fmt.Sprintf("%s %s %v", method, path, shown), status, answer
}

func sorted(keys ...string) []string {
	slices.Sort(keys)
	return keys
}

func checkFailedReopen(t *testing.T, s *treeStory, writer treeWriter, tr ruleTrees, send func(treeWriter, string, string, map[string]any) (string, int, []byte)) {
	t.Helper()
	trigger := "fail_after_the_status_of_" + strings.ReplaceAll(strings.ToLower(tr.b), "-", "_")
	if _, err := s.db.Exec(t.Context(), fmt.Sprintf(`
		create function %[1]s() returns trigger language plpgsql as $$
		begin
			raise exception 'the test fails the reopen after the write of the status of %[2]s';
		end $$;
		create trigger %[1]s before insert on events for each row
		when (new.issue_key = '%[2]s' and new.type = 'issue.updated') execute function %[1]s();
	`, trigger, tr.b)); err != nil {
		t.Fatalf("make the append of %s's issue.updated fail: %v", tr.b, err)
	}
	before := s.fingerprintOf(tr.keys())
	request, status, answer := send(writer, http.MethodPatch, "/api/v2/issues/"+tr.c, map[string]any{"status": "todo"})
	if _, err := s.db.Exec(t.Context(), fmt.Sprintf(`drop trigger %[1]s on events; drop function %[1]s()`, trigger)); err != nil {
		t.Fatalf("remove the fault: %v", err)
	}
	if status/100 == 2 {
		t.Errorf("%s with the fault after the write of %s: status=%d body=%s, want it to fail (as the %s)", request, tr.b, status, answer, writer)
	}
	s.requireTrees("write 8 as the "+string(writer), tr, tr.planted(false))
	if after := s.fingerprintOf(tr.keys()); after != before {
		t.Errorf("the failed reopen of %s as the %s changed the trees:\nbefore\n%s\nafter\n%s", tr.c, writer, before, after)
	}
	var open []string
	if err := s.db.QueryRow(t.Context(), `select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is null`,
		[]string{tr.a, tr.b, tr.c}).Scan(&open); err != nil || len(open) != 0 {
		t.Errorf("after the failed reopen as the %s %v hold no closed_at (%v), want each still closed", writer, open, err)
	}
}

func checkBottomUpCloses(t *testing.T, s *treeStory, tr ruleTrees, reopenedAfter int64) {
	t.Helper()
	listed := s.listed
	daemon := signedScratchDaemonTransport(t, listed, nil)
	documents := &personHandoverRig{t: t, baseURL: s.board.base}
	documents.approve(documents.uploadDocument(tr.c, "verification.md", ":::check{#c1 when=\"default_branch\"}\nThe default branch carries the change of C.\n:::\n"))
	documents.approve(documents.uploadDocument(tr.b, "verification.md", ":::check{#b1 when=\"default_branch\"}\nThe default branch carries the document of B.\n:::\n"))
	documents.approve(documents.uploadDocument(tr.a, "verification.md", ":::check{#a1 when=\"default_branch\"}\nThe default branch carries the document of A.\n:::\n"))
	closeOf := func(key string) (int, string, []byte) {
		t.Helper()
		revision := s.issue(key).LastSeq
		status, answer, err := storyCall(http.MethodPost, s.board.base+"/api/v2/issues/"+key+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": revision}, daemon)
		if err != nil {
			t.Fatalf("ask the close of %s: %v", key, err)
		}
		var answered struct {
			Code    string `json:"code"`
			Outcome string `json:"outcome"`
		}
		_ = json.Unmarshal(answer, &answered)
		if answered.Outcome == closedOutcome {
			return status, answered.Outcome, answer
		}
		return status, answered.Code, answer
	}
	stillOpen := func(key, below string) {
		t.Helper()
		if status, got, answer := closeOf(key); status == http.StatusOK || got == closedOutcome {
			t.Errorf("the close answered %d %s (%s), want it refused while %s is open", status, answer, key, below)
		}
		if read := s.issue(key); read.Status != "in_progress" {
			t.Errorf("%s is %s while %s is open, want in_progress", key, read.Status, below)
		}
	}
	refused := func(key, code, naming string) {
		t.Helper()
		status, got, answer := closeOf(key)
		if got != code || !strings.Contains(string(answer), naming) {
			t.Errorf("the close answered %d %s (%s), want %s naming %s", status, answer, key, code, naming)
		}
		if read := s.issue(key); read.Status != "in_progress" {
			t.Errorf("%s is %s after its refused close, want in_progress", key, read.Status)
		}
	}
	closes := func(key string) {
		t.Helper()
		if status, got, answer := closeOf(key); got != closedOutcome {
			t.Errorf("the close of %s answered %d %s, want it closed", key, status, answer)
		}
	}
	pass := func(key, check, commit string) {
		t.Helper()
		if read := s.issue(key); read.Status == "done" {
			t.Errorf("%s is done before the pass of %s", key, check)
		}
		status, answer := s.call(asThePerson, listed, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]any{
			"check": check, "verdict": "pass", "commit": commit, "observed": "The named commit carries the change.",
			"negative_control": "A commit without the change does not carry it."})
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("record the pass of %s on %s: status=%d body=%s", check, key, status, answer)
		}
	}

	stillOpen(tr.a, tr.c)
	stillOpen(tr.b, tr.c)
	s.move(tr.c, "in_progress")
	recordScratchProtectedMerges(t, s.board.database, scratchProtectedMerge{issue: tr.c, commit: blockersDefaultHead})
	stillOpen(tr.a, tr.c)
	stillOpen(tr.b, tr.c)
	pass(tr.c, "c1", blockersDefaultHead)
	closes(tr.c)
	refused(tr.b, "CLOSE_CHECK_PENDING", "b1")
	stillOpen(tr.a, tr.b)
	pass(tr.b, "b1", blockersDefaultHead)
	pass(tr.a, "a1", blockersDefaultHead)
	refused(tr.a, "CLOSE_CHILD_OPEN", tr.b)
	closes(tr.b)
	closes(tr.a)

	var order []string
	writesOf := map[string][]string{}
	for _, key := range []string{tr.a, tr.b, tr.c} {
		for _, event := range s.events(key) {
			if event.ID <= reopenedAfter {
				continue
			}
			var payload struct {
				Status string `json:"status"`
				Close  struct {
					Disposition string `json:"disposition"`
				} `json:"close"`
			}
			_ = json.Unmarshal(event.Payload, &payload)
			switch {
			case event.Type == "issue.closed":
				order = append(order, fmt.Sprintf("%d %s", event.ID, key))
				writesOf[key] = append(writesOf[key], strings.Join([]string{event.Type, payload.Status, event.Actor.ID, payload.Close.Disposition}, " "))
			case event.Type == "issue.updated" && slices.Contains(event.changed(), "status"):
				writesOf[key] = append(writesOf[key], strings.Join([]string{event.Type, payload.Status, event.Actor.ID, payload.Close.Disposition}, " "))
			}
		}
	}
	rule := ""
	for _, key := range []string{tr.b, tr.a} {
		got := writesOf[key]
		if len(got) == 2 && rule == "" {
			rule = strings.Fields(got[0])[2]
		}
		want := []string{
			strings.Join([]string{"issue.updated", "in_progress", rule, ""}, " "),
			strings.Join([]string{"issue.closed", "done", dispatch.DaemonSession(listed), "verified"}, " "),
		}
		if !slices.Equal(got, want) || rule == "smoke" || rule == dispatch.DaemonSession(listed) {
			t.Errorf("the status writes of %s since the reopen of %s are %q, want the rule's reopen then the daemon's verified close", key, tr.c, got)
		}
	}
	slices.SortFunc(order, func(x, y string) int {
		var i, j int
		fmt.Sscan(x, &i)
		fmt.Sscan(y, &j)
		return i - j
	})
	var keys []string
	for _, entry := range order {
		keys = append(keys, strings.Fields(entry)[1])
	}
	if want := []string{tr.c, tr.b, tr.a}; !slices.Equal(keys, want) {
		t.Errorf("the closes since the reopen came in the order %v, want %v", keys, want)
	}
}
