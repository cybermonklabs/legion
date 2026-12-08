package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The near-copy gate while the search table's worker is stopped. No test server runs the worker
// (drainSearchItems says why), so a case's worker stands where the case last ran its batches
// itself (takeEveryWrite), and every write after that is one the worker has not taken: the gate
// reads those issues live and every issue before that place from search_items (the gate's read of
// the search table, duplicates.go). Each case reads which way the gate reads its issue
// (requireTaken), so a case cannot pass on the path it does not name.

// nearCopyIndexWorld is one near-copy case's server, on a held clock with its gate under the
// case's own bound (nearCopyVerdictOptions), and the event horizon the case's runs of the worker
// read up to.
type nearCopyIndexWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	horizon  *events.Horizon
	project  string
}

// newNearCopyIndexWorld starts a server of its own and creates project on it. Its store computes
// the worker's reach 50 ms behind the database's clock (asOfReachMargin) rather than production's
// second, so takeEveryWrite waits that much less.
func newNearCopyIndexWorld(t *testing.T, project string) nearCopyIndexWorld {
	t.Helper()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	database.TextVersionsReachMargin = asOfReachMargin
	createDuplicateTestProject(t, handler, project)
	return nearCopyIndexWorld{handler: handler, database: database, deps: deps, horizon: events.NewHorizon(database.Pool), project: project}
}

// takeEveryWrite runs the worker's batches to the horizon (store.IndexToHorizon) until the reach
// they store is at or past the database's clock as the call read it, so every write committed
// before the call is one the gate reads from search_items, and then leaves the worker stopped.
// A reach stays the store's margin behind the database's clock (store.ComputeTextVersionsReach),
// so it first waits until that clock is that margin past the moment it read (awaitDatabasePast).
func (w nearCopyIndexWorld) takeEveryWrite(t *testing.T) {
	t.Helper()
	now := databaseClock(t, w.database)
	awaitDatabasePast(t, w.database, now.Add(cmp.Or(w.database.TextVersionsReachMargin, time.Second)))
	testwait.Until(t, "the search table's worker to store a reach at or past "+now.Format(time.RFC3339Nano)+" (the reach it stored)", func() (string, bool) {
		if err := w.database.IndexToHorizon(t.Context(), w.horizon); err != nil {
			t.Fatalf("run the search table's worker to the horizon: %v", err)
		}
		_, reach, err := w.database.SearchItemsCursor(t.Context())
		if err != nil {
			t.Fatalf("read the search table's reach: %v", err)
		}
		if reach == nil {
			return "none", false
		}
		return reach.Format(time.RFC3339Nano), !reach.Before(now)
	})
}

// requireTaken fails unless the gate reads key the way taken says: from search_items, its
// updated_at at or before the worker's stored reach, or live.
func (w nearCopyIndexWorld) requireTaken(t *testing.T, key string, taken bool) {
	t.Helper()
	var read bool
	if err := w.database.Pool.QueryRow(t.Context(), `
		select coalesce(i.updated_at <= (select c.reach from search_items_cursor c where c.id = 1), false)
		  from issues i where i.key = $1`, key).Scan(&read); err != nil {
		t.Fatalf("read whether the worker has taken %s: %v", key, err)
	}
	if read != taken {
		t.Fatalf("the worker has taken %s: %t, want %t", key, read, taken)
	}
}

// indexedText is the text of the row search_items holds of the item (kind, id), "" for none.
func (w nearCopyIndexWorld) indexedText(t *testing.T, kind, id string) string {
	t.Helper()
	var text string
	if err := w.database.Pool.QueryRow(t.Context(),
		`select coalesce((select s.text from search_items s where s.kind = $1 and s.id = $2), '')`, kind, id).Scan(&text); err != nil {
		t.Fatalf("read search_items' row of %s %s: %v", kind, id, err)
	}
	return text
}

// create sends a create of the world's project as alice, with the fields of body beside it.
func (w nearCopyIndexWorld) create(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["project"] = w.project
	return createIssueRequest(t, w.handler, body)
}

// requireNearCopyRefusalNaming fails unless response is the gate's 409 and names key among its candidates.
func requireNearCopyRefusalNaming(t *testing.T, response *httptest.ResponseRecorder, key string) {
	t.Helper()
	refusal := requireDuplicateRefusal(t, response)
	if !slices.ContainsFunc(refusal.Candidates, func(candidate model.DuplicateCandidate) bool { return candidate.Key == key }) {
		t.Fatalf("the refusal names %+v, want %s among them", refusal.Candidates, key)
	}
}

// nearCopyIndexTitle is a title of the near copies below, whose words no spec of theirs holds.
const nearCopyIndexTitle = "Astrolabe calibration drifts after a reseat"

// A near copy of an open issue is refused, naming that issue, with the search table's worker
// stopped before the write that made the issue what the copy copies: the issue's create, a
// retitle, a new version of its spec. The create of the copy follows the write at once, with no
// wait, drain, refill or refresh between them, so the gate meets the issue only as its live read
// computes it. The last row is the issue the worker took, which the gate reads from search_items.
//
// Negative control: a gate whose statements read search_items alone, with no live read, lets
// each copy of the first three rows in (201); seen failing so.
func TestANearCopyIsRefusedWhileTheWorkAfterTheCommitIsStopped(t *testing.T) {
	t.Parallel()
	const retitled = "Orchard pickers cannot log a crate"
	for _, row := range []struct {
		name string
		// write makes the original and leaves the worker where the row stops it, and answers the
		// original and the title and spec its near copy holds.
		write func(t *testing.T, w nearCopyIndexWorld) (original, title, spec string)
		// taken is whether the gate reads the original from search_items.
		taken bool
	}{
		{name: "an issue created after the worker's place", write: func(t *testing.T, w nearCopyIndexWorld) (string, string, string) {
			w.takeEveryWrite(t)
			original := requireCreatedIssue(t, w.create(t, map[string]any{"title": nearCopyIndexTitle, "spec": duplicateSpecAstrolabe}))
			if text := w.indexedText(t, "issue", original.Key); text != "" {
				t.Fatalf("search_items holds a row of %s with the worker stopped: %q", original.Key, text)
			}
			return original.Key, nearCopyIndexTitle, duplicateSpecAstrolabe
		}},
		// A title alone, so the copy of the new title shares no word with the title the worker
		// took: a gate that read the issue's row would score the copy 0.
		{name: "a retitle after the worker's place", write: func(t *testing.T, w nearCopyIndexWorld) (string, string, string) {
			original := requireCreatedIssue(t, w.create(t, map[string]any{"title": nearCopyIndexTitle}))
			w.takeEveryWrite(t)
			w.requireTaken(t, original.Key, true)
			wantStatus(t, "retitle "+original.Key, dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+original.Key,
				map[string]any{"title": retitled}, "alice"), http.StatusOK)
			if text := w.indexedText(t, "issue", original.Key); !strings.Contains(text, "Astrolabe") || strings.Contains(text, "Orchard") {
				t.Fatalf("search_items' row of %s is %q after the retitle, want the title the worker took", original.Key, text)
			}
			return original.Key, retitled, ""
		}},
		// The title is the two words the copy shares with the spec the worker took: a gate that
		// read the issue's rows would score the copy a small share of its words.
		{name: "a new version of the spec after the worker's place", write: func(t *testing.T, w nearCopyIndexWorld) (string, string, string) {
			const title = "Field notes"
			original := requireCreatedIssue(t, w.create(t, map[string]any{"title": title, "spec": duplicateSpecHarvest}))
			settleDocumentNow(t, w.deps.Docs.(*docs.Service), w.database, original.PrimaryArtifactID)
			w.takeEveryWrite(t)
			w.requireTaken(t, original.Key, true)
			uploadDocument(t, w.handler, "/api/v1/issues/"+original.Key, "spec.md", duplicateSpecAstrolabe)
			if text := w.indexedText(t, "document", original.PrimaryArtifactID); !strings.Contains(text, "weighbridge") || strings.Contains(text, "gnomon") {
				t.Fatalf("search_items' row of %s's spec is %q after the new version, want the version the worker took", original.Key, text)
			}
			return original.Key, title, duplicateSpecAstrolabe
		}},
		{name: "an issue the worker took", taken: true, write: func(t *testing.T, w nearCopyIndexWorld) (string, string, string) {
			original := requireCreatedIssue(t, w.create(t, map[string]any{"title": nearCopyIndexTitle, "spec": duplicateSpecAstrolabe}))
			w.takeEveryWrite(t)
			return original.Key, nearCopyIndexTitle, duplicateSpecAstrolabe
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newNearCopyIndexWorld(t, "STOP")
			original, title, spec := row.write(t, w)
			w.requireTaken(t, original, row.taken)
			requireNearCopyRefusalNaming(t, w.create(t, map[string]any{"title": title, "spec": spec}), original)
		})
	}
}

// The gate keeps every exclusion it had while the search table's worker is stopped before the
// original is written, and so while it reads the original live: a forced create runs the gate and
// goes in, recording the original it forced past; a create naming a GitHub issue runs no gate; a
// copy of a done issue and a copy of its own parent go in; and a short text is refused only as a
// copy holding the same lexemes. The rows marked taken make the same writes with the worker run
// past the original instead, so the gate reads it from search_items.
func TestTheNearCopyGateKeepsItsExclusionsWhileTheWorkAfterTheCommitIsStopped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// title and spec are the original's, which the row's copy copies.
		title, spec string
		// taken runs the worker past the original before the copy; otherwise it is stopped
		// before the original.
		taken bool
		// copy sends the row's copy of the original and holds the gate's answer to it.
		copy func(t *testing.T, w nearCopyIndexWorld, original model.Issue)
		// before runs after the original is written and before the worker is run past it.
		before func(t *testing.T, w nearCopyIndexWorld, original model.Issue)
	}{
		{name: "a forced create", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe,
			copy: func(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
				response := w.create(t, map[string]any{"title": nearCopyIndexTitle, "spec": duplicateSpecAstrolabe, "force": true})
				requireAnsweredCreate(t, response)
				matches := createdSuggestions(t, response).TitleMatches
				if !slices.ContainsFunc(matches, func(match model.DuplicateCandidate) bool { return match.Key == original.Key }) {
					t.Fatalf("the forced create went past %+v, want %s among them", matches, original.Key)
				}
			}},
		{name: "a create naming a GitHub issue", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe,
			copy: func(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
				checks := len(nearCopyChecksOf(t, w.handler, url.Values{"project": {w.project}}).Checks)
				requireCreatedIssue(t, w.create(t, map[string]any{
					"external": "owner/repo#41", "title": nearCopyIndexTitle, "spec": duplicateSpecAstrolabe,
				}))
				if after := len(nearCopyChecksOf(t, w.handler, url.Values{"project": {w.project}}).Checks); after != checks {
					t.Fatalf("the import added %d near_copy_checks rows, want none: it runs no gate", after-checks)
				}
			}},
		{name: "a copy of a done issue", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe, before: closeNearCopyOriginal,
			copy: requireNearCopyLetIn(nil)},
		{name: "a copy of a done issue the worker took", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe, taken: true,
			before: closeNearCopyOriginal, copy: requireNearCopyLetIn(nil)},
		{name: "a copy of its own parent", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe,
			copy: requireNearCopyLetIn(func(original model.Issue) map[string]any { return map[string]any{"parent": original.Key} })},
		{name: "a copy of its own parent the worker took", title: nearCopyIndexTitle, spec: duplicateSpecAstrolabe, taken: true,
			copy: requireNearCopyLetIn(func(original model.Issue) map[string]any { return map[string]any{"parent": original.Key} })},
		{name: "a short text", title: "Held by a running agent", copy: requireShortNearCopy},
		{name: "a short text the worker took", title: "Held by a running agent", taken: true, copy: requireShortNearCopy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newNearCopyIndexWorld(t, "KEEP")
			if !row.taken {
				w.takeEveryWrite(t)
			}
			body := map[string]any{"title": row.title}
			if row.spec != "" {
				body["spec"] = row.spec
			}
			original := requireCreatedIssue(t, w.create(t, body))
			if row.before != nil {
				row.before(t, w, original)
			}
			if row.taken {
				w.takeEveryWrite(t)
			}
			w.requireTaken(t, original.Key, row.taken)
			row.copy(t, w, original)
		})
	}
}

// closeNearCopyOriginal closes the original, its spec settled first so the close does not compete
// with a scheduled settlement.
func closeNearCopyOriginal(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
	t.Helper()
	settleDocumentNow(t, w.deps.Docs.(*docs.Service), w.database, original.PrimaryArtifactID)
	wantStatus(t, "close "+original.Key, dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+original.Key,
		map[string]string{"status": "done"}, "alice"), http.StatusOK)
}

// requireNearCopyLetIn is a row's copy that holds the original's title and spec and the fields
// more gives it, which the gate answers and lets in.
func requireNearCopyLetIn(more func(original model.Issue) map[string]any) func(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
	return func(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
		t.Helper()
		body := map[string]any{"title": nearCopyIndexTitle, "spec": duplicateSpecAstrolabe}
		if more != nil {
			for field, value := range more(original) {
				body[field] = value
			}
		}
		requireAnsweredCreate(t, w.create(t, body))
	}
}

// requireShortNearCopy holds the gate below duplicateMinTerms, which refuses a short title only
// as a copy holding the same lexemes: the title that differs in its one meaning word goes in,
// and the same title is refused naming the original.
func requireShortNearCopy(t *testing.T, w nearCopyIndexWorld, original model.Issue) {
	t.Helper()
	requireAnsweredCreate(t, w.create(t, map[string]any{"title": "Held by a stopped agent"}))
	requireNearCopyRefusalNaming(t, w.create(t, map[string]any{"title": "Held by a running agent"}), original.Key)
}

// nearCopyLiveReadMost is the most issues the worker has not taken that
// TestTheNearCopyGatesLiveReadCoversNIssuesWithinItsBound seeds, so the test ends whatever the
// machine.
const nearCopyLiveReadMost = 8192

// nearCopyLiveReadSpec is the spec of each issue that test seeds: the two fixture specs, nine
// times over, about 4 KB.
var nearCopyLiveReadSpec = strings.Repeat(duplicateSpecAstrolabe+"\n\n"+duplicateSpecHarvest+"\n\n", 9)

// seedUntakenIssues writes issues from+1 to to of project, each an open issue holding title and a
// primary document whose one version holds spec, by SQL: no write appends an event, and each is
// stamped after the worker's place, so the gate reads each one live.
func seedUntakenIssues(t *testing.T, database *store.Store, project string, from, to int, title, spec string) {
	t.Helper()
	seedExec(t, database, fmt.Sprintf("issues %d to %d of %s", from+1, to, project), `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || n, $1, n, $4, 'todo', '{"kind":"user","id":"alice"}', 'Z' || lpad(n::text, 8, '0')
		  from generate_series($2::int + 1, $3::int) n`, project, from, to, title)
	seedExec(t, database, fmt.Sprintf("the specs of issues %d to %d of %s", from+1, to, project), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select $1::text || '-' || n, $1, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'
		  from generate_series($2::int + 1, $3::int) n`, project, from, to)
	seedExec(t, database, fmt.Sprintf("the spec versions of issues %d to %d of %s", from+1, to, project), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 1, $4, '[]'
		  from generate_series($2::int + 1, $3::int) n
		  join artifacts a on a.issue_key = $1::text || '-' || n and a.is_primary`, project, from, to, spec)
}

// TestTheNearCopyGatesLiveReadCoversNIssuesWithinItsBound measures how many issues the search
// table's worker has not taken the gate's live read covers within production's bound
// (duplicateGateTimeout, 2 s, D4). With the worker stopped at an empty project, it seeds N open
// issues of the project, each a title and a 4 KB spec, for N = 1, 2, 4, ... up to
// nearCopyLiveReadMost, and after each seed times the gate's whole read
// (readDuplicateCandidates) of a near copy of them all, three times, under that bound. It logs
// each N's times and the largest N whose median read ended within the bound. A read past the
// bound is the gate's rule, not a fault (the create goes in unchecked), so the test fails only
// where the read of a single such issue does not end within it.
func TestTheNearCopyGatesLiveReadCoversNIssuesWithinItsBound(t *testing.T) {
	// Not parallel: it times the gate's read against duplicateGateTimeout's 2 s, which the tests
	// beside it would slow.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	database.TextVersionsReachMargin = asOfReachMargin
	const project = "LIVE"
	createDuplicateTestProject(t, handler, project)
	w := nearCopyIndexWorld{handler: handler, database: database, horizon: events.NewHorizon(database.Pool), project: project}
	w.takeEveryWrite(t)
	t.Logf("each issue holds the title %q and a spec of %d bytes", nearCopyIndexTitle, len(nearCopyLiveReadSpec))

	largest, seeded := 0, 0
	for n := 1; n <= nearCopyLiveReadMost; n *= 2 {
		seedUntakenIssues(t, database, project, seeded, n, nearCopyIndexTitle, nearCopyLiveReadSpec)
		seeded = n
		w.requireTaken(t, fmt.Sprintf("%s-%d", project, n), false)
		reads := make([]time.Duration, 3)
		answered := 0
		for at := range reads {
			ctx, cancel := context.WithTimeout(t.Context(), duplicateGateTimeout)
			started := time.Now()
			candidates, err := served.readDuplicateCandidates(ctx, model.Actor{Kind: "user", ID: "alice"}, everyProject, project,
				nearCopyIndexTitle, nearCopyLiveReadSpec, nil, duplicateGateTimeout, duplicateNudgeScore)
			reads[at] = time.Since(started)
			cancel()
			switch {
			case err == nil:
				if len(candidates) == 0 {
					t.Fatalf("the gate's read of %d issues the worker has not taken found no near copy, so it scored none of them", n)
				}
				answered++
			case nearCopyBoundHit(err):
			default:
				t.Fatalf("the gate's read of %d issues the worker has not taken failed: %v", n, err)
			}
		}
		slices.Sort(reads)
		median := reads[len(reads)/2]
		fits := answered >= 2 && median <= duplicateGateTimeout
		t.Logf("%d issues the worker has not taken: the gate's read took %v, %v and %v, median %v; %d of 3 ended within %v",
			n, reads[0].Round(time.Millisecond), reads[1].Round(time.Millisecond), reads[2].Round(time.Millisecond),
			median.Round(time.Millisecond), answered, duplicateGateTimeout)
		if !fits {
			break
		}
		largest = n
	}
	if largest == 0 {
		t.Fatalf("the gate's read of one issue the worker has not taken did not end within %v", duplicateGateTimeout)
	}
	if largest == nearCopyLiveReadMost {
		t.Logf("the gate's live read covered every count seeded within %v: at least %d issues the worker has not taken", duplicateGateTimeout, largest)
		return
	}
	t.Logf("the largest count of issues the worker has not taken whose gate read ended within %v: %d (of the counts 1, 2, 4, ...)", duplicateGateTimeout, largest)
}
