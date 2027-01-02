package architecture

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/architecture/notes"
	"github.com/cybermonklabs/legion/dispatch/internal/cichecks"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// storeBlob is the path end of the blob of store.md, the last note of twoNotes a read takes.
const storeBlob = "/git/blobs/blob-store.md"

// partsSource is a source whose GitHub answers each request whose path ends with a key of failing
// with that status. It records in order the paths of the head lookups, trees and blobs it gets.
type partsSource struct {
	fake     *fakeSource
	importer *Importer
	database *store.Store
	requests *allRequests
	mu       sync.Mutex
	failing  map[string]int
	reads    []string
}

func newPartsSource(t *testing.T, files map[string]string) *partsSource {
	t.Helper()
	s := &partsSource{fake: &fakeSource{t: t, files: files}, failing: map[string]int{}}
	s.importer, s.database = newImporterFixture(t, s.fake)
	upstream := s.fake.handler()
	s.requests = countedRequests(t, s.importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := 0
		s.mu.Lock()
		if strings.Contains(r.URL.Path, "/commits/") || strings.Contains(r.URL.Path, "/git/") {
			s.reads = append(s.reads, r.URL.Path)
		}
		for suffix, failing := range s.failing {
			if strings.HasSuffix(r.URL.Path, suffix) {
				status = failing
			}
		}
		s.mu.Unlock()
		if status != 0 {
			writeStatus(w, status)
			return
		}
		upstream.ServeHTTP(w, r)
	}))
	return s
}

// fail makes GitHub answer each request whose path ends with suffix with status, or, with status
// 0, answer it again.
func (s *partsSource) fail(suffix string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.failing, suffix)
		return
	}
	s.failing[suffix] = status
}

// readsOf runs read and answers the paths of the head lookups, trees and blobs it asked GitHub
// for, in order.
func (s *partsSource) readsOf(read func()) []string {
	s.mu.Lock()
	from := len(s.reads)
	s.mu.Unlock()
	read()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads[from:])
}

// failedRead runs a push's read that GitHub fails with a 503 on the request whose path ends with
// suffix, after which GitHub answers that request again. The read keeps the parts it got.
func (s *partsSource) failedRead(t *testing.T, suffix string) {
	t.Helper()
	s.fail(suffix, http.StatusServiceUnavailable)
	pushImport(t, s.importer)
	s.fail(suffix, 0)
	if recorded := recordedImport(t, s.database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("the read GitHub failed on %s recorded %s; want a failure", suffix, recorded)
	}
	if kept := keptPartsOf(t, s.database); kept == "null" {
		t.Fatalf("the read GitHub failed on %s kept no parts; want the listings and blobs it got", suffix)
	}
}

// dropParts drops CORE's kept parts, as the release before keeps none.
func (s *partsSource) dropParts(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
		t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
	}
}

// retryNow runs CORE's retry, as at its retry time (read_retry_at, the column a save's hold uses).
func retryNow(t *testing.T, importer *Importer, database *store.Store) {
	t.Helper()
	reachTheSaveHold(t, database)
	drainOwed(t, importer)
}

func keptPartsOf(t *testing.T, database *store.Store) string {
	t.Helper()
	var kept string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(read_parts::text, 'null') from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&kept); err != nil {
		t.Fatalf("read CORE's kept parts: %v", err)
	}
	return kept
}

// keptBlobs and keptMaps answer the SHAs of the notes' blobs and of the CI checks map's blobs that
// CORE's parts keep.
func keptBlobs(t *testing.T, database *store.Store) []string {
	t.Helper()
	return keptSHAs(t, database, "blobs")
}

func keptMaps(t *testing.T, database *store.Store) []string {
	t.Helper()
	return keptSHAs(t, database, "maps")
}

func keptSHAs(t *testing.T, database *store.Store, member string) []string {
	t.Helper()
	var shas []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(sha order by sha), '{}')
		from architecture_sources, jsonb_object_keys(coalesce(read_parts -> $2::text, '{}')) sha
		where project_key = 'CORE' and repo = $1
	`, archRepo, member).Scan(&shas); err != nil {
		t.Fatalf("read CORE's kept %s: %v", member, err)
	}
	return shas
}

func requireHeadLookupFirst(t *testing.T, what string, reads []string) {
	t.Helper()
	if len(reads) == 0 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after %s the read asked GitHub for %v; want the head lookup first, not the part the failed read stopped at", what, reads)
	}
}

// anotherBuild answers an importer of another build on importer's database and GitHub, as a process
// of the next release in a rolling deploy.
func anotherBuild(t *testing.T, importer *Importer) *Importer {
	t.Helper()
	other := NewImporter(importer.store, importer.github, events.NewBroker()).ServesBuild("another-build")
	other.PushIntakeHold = importer.PushIntakeHold
	t.Cleanup(other.Close)
	return other
}

// saveInSettings saves CORE's source in Settings as this release's handler does.
func saveInSettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by,
			read_owed_at, read_marks, read_retry_at)
		values ('CORE', $1, 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 1, now() + interval '5 minutes')
		on conflict (project_key, repo) do update set
			branch = excluded.branch,
			enabled = true,
			installation_id = excluded.installation_id,
			created_by = excluded.created_by,
			last_sync_at = null,
			last_commit = null,
			last_tree_sha = null,
			last_error = null,
			last_error_class = null
	`, archRepo); err != nil {
		t.Fatalf("save CORE's source in Settings: %v", err)
	}
}

// releaseBeforeImports writes on CORE's source what the release before's read of twoNotes at
// commitOne writes. That release knows no read_parts, so it leaves them as they are.
func releaseBeforeImports(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = now(), last_commit = $1, last_error = null, last_tree_sha = $2, succeeded_at = now(),
		    failed_tree_sha = null, failed_tree_kind = null, failed_tree_build = null, failed_tree_at = null
		where project_key = 'CORE' and repo = $3
	`, commitOne, archTreeSHA(commitOne, twoNotes(), false), archRepo); err != nil {
		t.Fatalf("write the release before's import of %s: %v", commitOne, err)
	}
}

// A read GitHub fails on a blob with a 503 keeps its parts, and its first retry asks for that blob
// first. GitHub then refuses the blob for good, as for a purged blob, with a 404 or a 422. The
// retry after the failed probe asks for the head first and fails on the blob again; the branch then
// moves with no push, and the next retry asks for the head first, so it imports the moved branch,
// as the release before's next pass does. The head sends GitHub no more requests, charged and
// total, than this release's reads with no part kept at the same times, which stand in for the
// release before's reads.
func TestAPartGitHubKeepsRefusingHidesNoMovedHeadFromTheNextRetry(t *testing.T) {
	t.Parallel()
	for _, refusal := range []int{http.StatusNotFound, http.StatusUnprocessableEntity} {
		t.Run(strconv.Itoa(refusal), func(t *testing.T) {
			t.Parallel()
			head := newPartsSource(t, twoNotes())
			head.failedRead(t, storeBlob)
			head.fail(storeBlob, refusal)
			if probed := head.readsOf(func() { retryNow(t, head.importer, head.database) }); len(probed) != 1 || !strings.HasSuffix(probed[0], storeBlob) {
				t.Fatalf("the first retry asked GitHub for %v; want only the blob the failed read stopped at", probed)
			}
			again := head.readsOf(func() { retryNow(t, head.importer, head.database) })
			requireHeadLookupFirst(t, "the failed probe", again)
			if recorded := recordedImport(t, head.database); len(again) == 0 || !strings.HasSuffix(again[len(again)-1], storeBlob) || !strings.Contains(recorded, " failed: ") {
				t.Fatalf("at the same commit the retry after the failed probe asked GitHub for %v and the source records %s; want the refused blob last, failed again", again, recorded)
			}
			head.fake.commit, head.fake.files = commitTwo, infraFiles()
			moved := head.readsOf(func() { retryNow(t, head.importer, head.database) })
			requireHeadLookupFirst(t, "the branch moved with no push", moved)
			if recorded := recordedImport(t, head.database); recorded != commitTwo {
				t.Fatalf("after the branch moved with no push the next retry asked GitHub for %v and the source records %s; want an import of %s", moved, recorded, commitTwo)
			}
			if got := sourceComponents(t, head.database); !slices.Equal(got, infraComponents) {
				t.Errorf("the retry imported %v; want %v", got, infraComponents)
			}

			before := newPartsSource(t, twoNotes())
			before.fail(storeBlob, http.StatusServiceUnavailable)
			pushImport(t, before.importer)
			before.fail(storeBlob, refusal)
			before.dropParts(t)
			pushImport(t, before.importer)
			before.dropParts(t)
			pushImport(t, before.importer)
			before.fake.commit, before.fake.files = commitTwo, infraFiles()
			before.dropParts(t)
			pushImport(t, before.importer)
			if recorded := recordedImport(t, before.database); recorded != commitTwo {
				t.Fatalf("the reads with no part kept record %s; want an import of %s", recorded, commitTwo)
			}
			h, b := head.requests.receipts(), before.requests.receipts()
			t.Logf("P2_1_RECEIPTS status=%d head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d",
				refusal, h.charged, h.total, b.charged, b.total)
			if h.charged > b.charged || h.total > b.total {
				t.Errorf("the head sent GitHub %+v and the reads with no part kept %+v; want no more, charged and total", h, b)
			}
		})
	}
}

// A read GitHub fails on a blob keeps the listings it got at commitOne. The branch then moves to
// commitTwo, where the notes hold one more note, by a force-push whose push arrives, or by a push
// that is lost, so that the retry reads it. Either read lists the trees at commitTwo and imports
// the notes listed there, not the listings kept at commitOne.
func TestAReadAtAnotherCommitTakesNoListingOfTheFailedReadsCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(*testing.T, *partsSource)
	}{
		{"the push of a force-push", func(t *testing.T, s *partsSource) { pushImport(t, s.importer) }},
		{"the retry after a lost push", func(t *testing.T, s *partsSource) { retryNow(t, s.importer, s.database) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			moved := twoNotes()
			moved["infra.md"] = infraFiles()["infra.md"]
			s.fake.commit, s.fake.files = commitTwo, moved
			reads := s.readsOf(func() { row.read(t, s) })
			if recorded := recordedImport(t, s.database); recorded != commitTwo {
				t.Fatalf("the read at %s records %s; want an import of %s", commitTwo, recorded, commitTwo)
			}
			for _, dir := range []string{dispatchDir, SourceDir} {
				if !slices.ContainsFunc(reads, func(path string) bool { return strings.HasSuffix(path, "/git/trees/"+commitTwo+":"+dir) }) {
					t.Errorf("the read at %s asked GitHub for %v; want the listing of %s at %s, not the one kept at %s", commitTwo, reads, dir, commitTwo, commitOne)
				}
			}
			want := []string{archRepo + " infra", archRepo + " server", archRepo + " store"}
			if got := sourceComponents(t, s.database); !slices.Equal(got, want) {
				t.Errorf("the read at %s imported %v; want %v, the notes listed at %s", commitTwo, got, want, commitTwo)
			}
		})
	}
}

// A retry by a process of another build takes the listings and blobs the failed read kept: it asks
// GitHub for the blob that read stopped at, then for the head, and lists no tree again.
func TestARetryByAnotherBuildListsNoTreeTheFailedReadGot(t *testing.T) {
	t.Parallel()
	s := newPartsSource(t, twoNotes())
	s.failedRead(t, storeBlob)
	reads := s.readsOf(func() { retryNow(t, anotherBuild(t, s.importer), s.database) })
	if len(reads) != 2 || !strings.HasSuffix(reads[0], storeBlob) || !strings.Contains(reads[1], "/commits/") {
		t.Errorf("the retry by another build asked GitHub for %v; want the blob the failed read stopped at, then the head, and no tree", reads)
	}
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Errorf("the retry by another build records %s; want an import of %s", recorded, commitOne)
	}
}

// A push, a save in Settings or a grant after a read GitHub failed on a blob asks for a read the
// head lookup must answer, so the read after it asks GitHub for the head first, not for the part
// the failed read stopped at.
func TestAMarkASaveOrAGrantAfterAFailedReadStartsTheRetryFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event func(*testing.T, *partsSource)
	}{
		{"a push", func(t *testing.T, s *partsSource) { pushImport(t, s.importer) }},
		{"a save in Settings", func(t *testing.T, s *partsSource) {
			saveInSettings(t, s.database)
			retryNow(t, s.importer, s.database)
		}},
		{"a grant", func(t *testing.T, s *partsSource) {
			grantReaches(t, s.importer, s.database, s.fake.installationID, "")
			retryNow(t, s.importer, s.database)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			reads := s.readsOf(func() { row.event(t, s) })
			requireHeadLookupFirst(t, row.name, reads)
			if recorded := recordedImport(t, s.database); recorded != commitOne {
				t.Errorf("the read after %s records %s; want an import of %s", row.name, recorded, commitOne)
			}
		})
	}
}

// Each answer to a read after a read GitHub failed on a blob drops the parts that read kept: a
// touch, after the release before imported the head; a projection; and a failure GitHub answered,
// notes that do not parse.
func TestEveryAnswerDropsTheKeptParts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answer  func(*testing.T, *partsSource)
		failure string
	}{
		{"a touch", func(t *testing.T, s *partsSource) {
			releaseBeforeImports(t, s.database)
			retryNow(t, s.importer, s.database)
		}, ""},
		{"a projection", func(t *testing.T, s *partsSource) { retryNow(t, s.importer, s.database) }, ""},
		{"an answered failure", func(t *testing.T, s *partsSource) {
			s.fake.commit, s.fake.files = commitTwo, unparsableFiles()
			pushImport(t, s.importer)
		}, "duplicate component id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			row.answer(t, s)
			recorded := recordedImport(t, s.database)
			if row.failure == "" && recorded != commitOne || row.failure != "" && !strings.Contains(recorded, row.failure) {
				t.Fatalf("after %s the source records %s; want %s", row.name, recorded, cmp.Or(row.failure, commitOne))
			}
			if kept := keptPartsOf(t, s.database); kept != "null" {
				t.Errorf("after %s the source keeps the parts %s; want none", row.name, kept)
			}
		})
	}
}

// The parts hold at most one notes set and one CI checks map. A read GitHub fails on a blob keeps
// the map's blob and the notes' blobs it got at commitOne. The branch moves with no push to
// commitTwo, whose notes and map differ. The retry probes the blob the read stopped at, which
// GitHub answers as it answers any blob it stored, then finds the moved head and fails on the
// .dispatch tree at commitTwo: it keeps the notes listing of commitOne, so the blobs it names, the
// probed one included, and the map's blob it got. The next retry lists both trees at commitTwo and
// fails on a blob there: the notes' blobs of commitOne and the map's blob of commitOne go, as no
// listing it holds names them. The read after it asks GitHub for the head and the blob alone.
func TestKeptPartsHoldOneNotesSetAndOneMap(t *testing.T) {
	t.Parallel()
	const firstMap, secondMap = "app_id: 15368\n", "app_id: 15369\n"
	s := newPartsSource(t, twoNotes())
	s.fake.ciChecks = new(firstMap)
	s.failedRead(t, storeBlob)
	requireKept := func(what string, blobs, maps []string) {
		t.Helper()
		if got := keptBlobs(t, s.database); !slices.Equal(got, blobs) {
			t.Errorf("%s kept the notes' blobs %v; want %v", what, got, blobs)
		}
		if got := keptMaps(t, s.database); !slices.Equal(got, maps) {
			t.Errorf("%s kept the map's blobs %v; want %v", what, got, maps)
		}
	}
	requireKept("the read GitHub failed on store.md", []string{"blob-server.md"}, []string{ciChecksBlobSHA(firstMap)})

	s.fake.commit, s.fake.files, s.fake.ciChecks = commitTwo, infraFiles(), new(secondMap)
	s.fail(commitTwo+":"+dispatchDir, http.StatusServiceUnavailable)
	moved := shortReads(s.readsOf(func() { retryNow(t, s.importer, s.database) }))
	if want := []string{"blobs/blob-store.md", "head", "trees/" + commitTwo + ":" + dispatchDir}; !slices.Equal(moved, want) {
		t.Errorf("the retry after the branch moved asked GitHub for %v; want %v: the probe, the head and the .dispatch tree at %s", moved, want, commitTwo)
	}
	if kept := keptPartsOf(t, s.database); !strings.Contains(kept, `"commit": "`+commitTwo+`"`) {
		t.Errorf("the read that failed at %s keeps %s; want its parts at %s", commitTwo, kept, commitTwo)
	}
	requireKept("the read that failed on the .dispatch tree at "+commitTwo, []string{"blob-server.md", "blob-store.md"}, []string{ciChecksBlobSHA(firstMap)})

	s.fail(commitTwo+":"+dispatchDir, 0)
	s.fail("/git/blobs/blob-infra.md", http.StatusServiceUnavailable)
	listed := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	requireHeadLookupFirst(t, "a probe of the streak", listed)
	requireKept("the read that failed on infra.md at "+commitTwo, []string{"blob-infra-db.md", "blob-infra-dns.md"}, []string{ciChecksBlobSHA(secondMap)})

	s.fail("/git/blobs/blob-infra.md", 0)
	last := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(last) != 2 || !strings.Contains(last[0], "/commits/") || !strings.HasSuffix(last[1], "/git/blobs/blob-infra.md") {
		t.Errorf("the last retry asked GitHub for %v; want the head and infra.md alone", last)
	}
	if recorded := recordedImport(t, s.database); recorded != commitTwo {
		t.Fatalf("the last retry records %s; want an import of %s", recorded, commitTwo)
	}
	if got := sourceComponents(t, s.database); !slices.Equal(got, infraComponents) {
		t.Errorf("the last retry imported %v; want %v", got, infraComponents)
	}
}

// In a rolling deploy the release before imports the head after this release's read GitHub
// failed on a blob, and leaves the parts that read kept. The retry asks GitHub for the head
// alone, as the release before's next read does, finds the head imported and touches the source;
// it does not ask first for the blob the failed read stopped at.
func TestARetryAfterTheReleaseBeforesAnswerStartsFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	s := newPartsSource(t, twoNotes())
	s.failedRead(t, storeBlob)
	releaseBeforeImports(t, s.database)
	reads := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(reads) != 1 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after the release before imported %s the retry asked GitHub for %v; want the head lookup alone", commitOne, reads)
	}
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Errorf("the retry records %s; want %s", recorded, commitOne)
	}
}

// shortReads names each path of reads by its end: "head" for a head lookup, else "trees/" and the
// tree's ref or "blobs/" and the blob's SHA.
func shortReads(reads []string) []string {
	short := make([]string, 0, len(reads))
	for _, path := range reads {
		if strings.Contains(path, "/commits/") {
			short = append(short, "head")
			continue
		}
		_, end, _ := strings.Cut(path, "/git/")
		short = append(short, end)
	}
	return short
}

// A push during a retry of a read GitHub failed on a blob, while the retry resolves the source,
// stops the retry's probe, so the retry asks GitHub for the head first. A push after a read looked
// the head up, when GitHub then fails that read's blob, waits through the read's backoff, as any
// mark does: a mark that sets no due time (a person's sync in another process) would otherwise
// leave the source due at once, and that person's sync reads again itself. Its mark stops the
// probe, so the retry asks GitHub for the head first: a named latency limit, the retry's wait.
func TestAPushDuringAFailingReadIsReadFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, arm string
		// prepare readies the source; begin starts the read the push comes during and answers the
		// hold that read waits in.
		prepare func(*testing.T, *partsSource)
		begin   func(*testing.T, *partsSource) *releasableHold
		// want is what GitHub is asked for after the push, until the push's workers end; retry,
		// when not nil, is what the next retry asks it for.
		want, retry []string
	}{
		{"while a retry resolves the source", "push_while_the_retry_resolves", func(t *testing.T, s *partsSource) {
			s.failedRead(t, storeBlob)
			s.fail(storeBlob, http.StatusServiceUnavailable)
			s.fake.holdInstallations = true
			reachTheSaveHold(t, s.database)
		}, func(_ *testing.T, s *partsSource) *releasableHold {
			s.importer.Wake()
			return &s.fake.installations
		}, []string{"head", "blobs/blob-store.md"}, nil},
		{"after a read looked the head up", "push_after_the_head_lookup", func(_ *testing.T, s *partsSource) {
			s.fail(storeBlob, http.StatusServiceUnavailable)
			s.fake.holdArchBlobs = true
		}, func(t *testing.T, s *partsSource) *releasableHold {
			if err := handPush(context.Background(), s.importer, archRepo, "main"); err != nil {
				t.Fatalf("the first push answered %v; want nil", err)
			}
			return &s.fake.blobs
		}, []string{"blobs/blob-store.md"}, []string{"head", "blobs/blob-store.md"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			row.prepare(t, s)
			before := s.requests.receipts()
			hold := row.begin(t, s)
			hold.waitHeld(t)
			s.mu.Lock()
			pushed := len(s.reads)
			s.mu.Unlock()
			if err := handPush(context.Background(), s.importer, archRepo, "main"); err != nil {
				t.Fatalf("the push answered %v; want nil", err)
			}
			hold.releaseHeld(t)
			waitForPushWorkers(t, s.importer)
			s.mu.Lock()
			after := shortReads(s.reads[pushed:])
			s.mu.Unlock()
			sent := s.requests.receipts().since(before)
			t.Logf("P2_1_PUSH_DURING_READ arm=%s after_push=%v charged=%d total=%d", row.arm, after, sent.charged, sent.total)
			if !slices.Equal(after, row.want) {
				t.Errorf("after the push GitHub was asked for %v; want %v", after, row.want)
			}
			if row.retry == nil {
				return
			}
			retried := s.readsOf(func() { retryNow(t, s.importer, s.database) })
			t.Logf("P2_1_PUSH_DURING_READ arm=%s retry=%v", row.arm, shortReads(retried))
			if !slices.Equal(shortReads(retried), row.retry) {
				t.Errorf("the retry after the backoff asked GitHub for %v; want %v, the push's head lookup first", shortReads(retried), row.retry)
			}
		})
	}
}

// A read GitHub fails on the CI checks map's blob with a 503 keeps that blob as the part it failed
// on. GitHub then answers the blob with more bytes than a file may hold, though the .dispatch tree
// lists it within that bound. The retry's probe asks GitHub for the map's blob before the head and
// refuses the map as the read does (readCIChecksMap), so the retry imports the notes, as the
// release before does, and asks GitHub for the map's blob once. A retry with no probe would ask for
// the head first and read the map's blob as the read does.
func TestAProbeRefusesAMapTooLargeAsTheReadDoes(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("#", notes.MaxFileSize+1)
	mapBlob := "/git/blobs/" + ciChecksBlobSHA(large)
	s := newPartsSource(t, twoNotes())
	s.fake.ciChecks, s.fake.ciChecksSize = &large, 14
	s.failedRead(t, mapBlob)
	reads := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Fatalf("the retry asked GitHub for %v and records %s; want an import of %s with the map refused", reads, recorded, commitOne)
	}
	if short, want := shortReads(reads), []string{"blobs/" + ciChecksBlobSHA(large), "head"}; len(short) < len(want) || !slices.Equal(short[:len(want)], want) {
		t.Errorf("the retry asked GitHub for %v; want %v first: the probe of the map's blob, then the head", short, want)
	}
	if asked := slices.DeleteFunc(slices.Clone(reads), func(path string) bool { return !strings.HasSuffix(path, mapBlob) }); len(asked) != 1 {
		t.Errorf("the retry asked GitHub for %v; want the map's blob once", reads)
	}
	if got, want := sourceComponents(t, s.database), []string{archRepo + " server", archRepo + " store"}; !slices.Equal(got, want) {
		t.Errorf("the retry imported %v; want %v", got, want)
	}
}

// pathNotes is a set of 47 notes, n01.md to n47.md; a read takes their blobs in that order.
func pathNotes() map[string]string {
	files := map[string]string{}
	for n := 1; n <= 47; n++ {
		files[noteName(n)] = fmt.Sprintf("---\ntitle: Note %02d\n---\nNote %02d.\n", n, n)
	}
	return files
}

func noteName(n int) string { return fmt.Sprintf("n%02d.md", n) }

// withNoteChanged answers pathNotes with note n's text changed.
func withNoteChanged(n int) map[string]string {
	files := pathNotes()
	files[noteName(n)] += "Changed.\n"
	return files
}

// firstNotes answers the first n notes of pathNotes, n01.md to nNN.md.
func firstNotes(n int) map[string]string {
	files := pathNotes()
	maps.DeleteFunc(files, func(name, _ string) bool { return name > noteName(n) })
	return files
}

// letteredNotes answers n notes named letter001.md to letterNNN.md, each of its own text; a read
// takes their blobs in that order.
func letteredNotes(letter string, n int) map[string]string {
	files := map[string]string{}
	for index := 1; index <= n; index++ {
		files[fmt.Sprintf("%s%03d.md", letter, index)] = fmt.Sprintf("---\ntitle: Note %s%03d\n---\nNote %s%03d.\n", letter, index, letter, index)
	}
	return files
}

// blobNamed matches the blob of the note name, whose SHA follows its content (blobShaFollowsContent).
func blobNamed(name string) func(string) bool {
	return func(path string) bool { return strings.Contains(path, "/git/blobs/blob-"+name+"-") }
}

// faultAt fails each request whose path matches, at the simulated time at alone.
func faultAt(at time.Duration, matches func(string) bool) func(time.Duration, string) bool {
	return func(now time.Duration, path string) bool { return now == at && matches(path) }
}

func faults(each ...func(time.Duration, string) bool) func(time.Duration, string) bool {
	return func(now time.Duration, path string) bool {
		return slices.ContainsFunc(each, func(fails func(time.Duration, string) bool) bool { return fails(now, path) })
	}
}

func endsWith(suffix string) func(string) bool {
	return func(path string) bool { return strings.HasSuffix(path, suffix) }
}

// blobOf matches the blob of note n, whose SHA follows its content (blobShaFollowsContent).
func blobOf(n int) func(string) bool {
	return func(path string) bool { return strings.Contains(path, "/git/blobs/blob-"+noteName(n)+"-") }
}

// pathRow is a read of pathNotes that GitHub fails at 0, and the retries after it.
type pathRow struct {
	name, arm string
	// files is the notes the branch holds at commitOne; nil: pathNotes.
	files map[string]string
	// moved is the notes the branch holds at commitTwo from 1 minute on, with no push; nil: the
	// branch stays at commitOne.
	moved map[string]string
	// branch, when not nil, answers the commit and the notes the branch holds at a simulated time,
	// moved with no push, in place of moved.
	branch func(time.Duration) (string, map[string]string)
	// padding adds that many files that no read takes to each .dispatch listing (dispatchPadding).
	padding int
	// firstBuild is the build the first process of each version serves; "": an unstamped one.
	firstBuild string
	// buildAt is when a process of another build starts to read the source; 0: none does.
	buildAt time.Duration
	// fails names the requests GitHub refuses with a 503 at a simulated time.
	fails func(time.Duration, string) bool
	// refuseAt, when not 0, is when the database refuses the head's write of the components: the
	// projection of the head's read at that time fails, and the read keeps its claim (endRead).
	refuseAt time.Duration
	// unchanged says no note changes, so the head lists the notes tree once.
	unchanged bool
	// answers is how many times GitHub may answer the head's reads for one tree or blob; 0: once.
	answers int
	// overUntil, when not 0, pins a named limit: just before the release before's hourly read number
	// overUntil the head has sent GitHub exactly overCharged charged requests and overTotal requests
	// in all more than the release before, and from that read on no more.
	overUntil              int
	overCharged, overTotal int64
	// allowance, when not nil, bounds a named limit: from the release before's hourly read at 1
	// hour 15 minutes 10 seconds on, the head sends GitHub at most that many charged requests and
	// requests in all more than the release before.
	allowance *receipts
}

// runPath simulates a day of the head's reads of row's source, a minute apart to 2 hours and then
// an hour apart, with the hourly mark, and measures them against two schedules of the release
// before, which this release's read with no part kept stands in for: a pass every 5 minutes, whose
// first pass after the read at 0 reads the source at 5 minutes, and a slow pass, at 15 minutes 10
// seconds; both then read it each hour. Through the release before's hourly read at 1 hour 15
// minutes 10 seconds and every later time to 24 hours, the head sends GitHub no more requests than
// either, charged and total, unless the row pins a named limit (overUntil, allowance). The head
// asks GitHub for each tree and blob once (or row.answers times), lists the notes tree once when
// no note changed, and imports the branch head. Where another build reads, the release before's
// stand-in reads from a new process at the same time.
func runPath(t *testing.T, row pathRow) {
	t.Helper()
	const horizon = 24 * time.Hour
	const hourlyRead = time.Hour + 15*time.Minute + 10*time.Second
	files := row.files
	if files == nil {
		files = pathNotes()
	}
	// source answers a source whose GitHub fails what row names at the simulated time its second
	// result sets, and whose branch that function moves as row moves it.
	source := func() (*outage, func(time.Duration)) {
		var now atomic.Int64
		o := newOutage(t, files, func(r *http.Request) bool { return row.fails(time.Duration(now.Load()), r.URL.Path) })
		o.fake.blobShaFollowsContent, o.fake.dispatchPadding = true, row.padding
		if row.firstBuild != "" {
			o.importer.ServesBuild(row.firstBuild)
		}
		return o, func(at time.Duration) {
			now.Store(int64(at))
			switch {
			case row.branch != nil:
				o.fake.commit, o.fake.files = row.branch(at)
			case row.moved != nil && at >= time.Minute:
				o.fake.commit, o.fake.files = commitTwo, row.moved
			}
		}
	}
	always := horizon + time.Hour
	started := time.Now()
	head, headAt := source()
	reader := head.importer
	var headReads []timedRead
	headAt(0)
	head.read(t, row.arm+"_head", &headReads, 0, always, func() { pushImport(t, reader) })
	for at := time.Duration(0); at < horizon; {
		step := time.Minute
		if at >= 2*time.Hour {
			step = time.Hour
		}
		at += step
		ageReads(t, head.database, step)
		if row.buildAt > 0 && at == row.buildAt {
			reader = anotherBuild(t, head.importer)
		}
		headAt(at)
		if row.refuseAt > 0 && at == row.refuseAt {
			refuseComponents(t, head.database)
		}
		head.read(t, row.arm+"_head", &headReads, at, always, func() {
			if at%time.Hour == 0 {
				reader.markStale(context.Background())
			}
			drainOwed(t, reader)
		})
		if row.refuseAt > 0 && at == row.refuseAt {
			acceptComponents(t, head.database)
		}
	}
	if took := time.Since(started); took > 45*time.Second {
		t.Fatalf("the simulated day took %v; want under 45s, so no retry time passed between its minutes", took)
	}
	if head.refused.Load() == 0 {
		t.Fatal("GitHub refused no request of the head's reads; want the read at 0 to fail")
	}

	for _, model := range []struct {
		name  string
		first time.Duration
	}{{"every_5_minutes", 5 * time.Minute}, {"slow_pass_15_minutes", 15*time.Minute + 10*time.Second}} {
		schedule := []time.Duration{0}
		for at := model.first; at <= horizon; at += time.Hour {
			schedule = append(schedule, at)
		}
		before, beforeAt := source()
		beforeReader := before.importer
		var beforeReads []timedRead
		previous := time.Duration(0)
		for _, at := range schedule {
			if row.buildAt > 0 && at >= row.buildAt && beforeReader == before.importer {
				beforeReader = anotherBuild(t, before.importer)
			}
			ageReads(t, before.database, at-previous)
			previous = at
			if _, err := before.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
				t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
			}
			beforeAt(at)
			before.read(t, row.arm+"_release_before", &beforeReads, at, always, func() { pushImport(t, beforeReader) })
		}
		if len(beforeReads) != len(schedule) {
			t.Fatalf("the release before's %d reads (%s) sent GitHub requests at %d of them; want every one", len(schedule), model.name, len(beforeReads))
		}
		for _, end := range []time.Duration{15 * time.Minute, 45 * time.Minute, time.Hour + 5*time.Minute, hourlyRead,
			2*time.Hour + 5*time.Minute, 2*time.Hour + 15*time.Minute + 10*time.Second, horizon} {
			h, b := sentBy(headReads, end), sentBy(beforeReads, end)
			t.Logf("P1_PATH_SUM arm=%s model=%s through=%s head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d",
				row.arm, model.name, end, h.charged, h.total, b.charged, b.total)
		}
		ends := []time.Duration{horizon}
		even := hourlyRead
		if row.overUntil > 0 {
			even = model.first + time.Duration(row.overUntil)*time.Hour
			over := even - time.Second
			h, b := sentBy(headReads, over), sentBy(beforeReads, over)
			t.Logf("P1_NAMED_LIMIT arm=%s model=%s through=%s head_over_charged=%d head_over_total=%d even_at=%s",
				row.arm, model.name, over, h.charged-b.charged, h.total-b.total, even)
			if h.charged-b.charged != row.overCharged || h.total-b.total != row.overTotal {
				t.Errorf("through %s, just before the release before's hourly read %d (%s), the head sent GitHub %+v and the release before %+v; want exactly %d charged and %d in all more",
					over, row.overUntil, model.name, h, b, row.overCharged, row.overTotal)
			}
		}
		// The sums change only at a read, so the bound and each read from it on cover every time to
		// 24 hours: in the 5-minute model no read falls between 1 hour 15 minutes 10 seconds and 2
		// hours 5 minutes, and only the bound itself checks that span (mutant-aba-allowance).
		ends = append(ends, even)
		for _, read := range slices.Concat(headReads, beforeReads) {
			if read.at >= even {
				ends = append(ends, read.at)
			}
		}
		var allowed receipts
		if row.allowance != nil {
			allowed = *row.allowance
			for _, end := range []time.Duration{hourlyRead, horizon} {
				h, b := sentBy(headReads, end), sentBy(beforeReads, end)
				t.Logf("P1_ALLOWANCE arm=%s model=%s through=%s head_over_charged=%d head_over_total=%d allowed_charged=%d allowed_total=%d",
					row.arm, model.name, end, h.charged-b.charged, h.total-b.total, allowed.charged, allowed.total)
			}
		}
		for _, end := range ends {
			if h, b := sentBy(headReads, end), sentBy(beforeReads, end); h.charged-b.charged > allowed.charged || h.total-b.total > allowed.total {
				t.Errorf("through %s the head sent GitHub %+v and the release before (%s) %+v; want at most %d charged and %d in all more",
					end, h, model.name, b, allowed.charged, allowed.total)
			}
		}
	}
	most := max(row.answers, 1)
	head.mu.Lock()
	listings := 0
	for path, answers := range head.answered {
		if answers > most {
			t.Errorf("GitHub answered the head's reads %d times for %s; want at most %d: a tree or blob a read got is kept", answers, path, most)
		}
		if strings.HasSuffix(path, ":"+SourceDir) {
			listings += answers
		}
	}
	head.mu.Unlock()
	if row.unchanged && listings != 1 {
		t.Errorf("GitHub listed the notes tree %d times for the head; want once, as no note changed", listings)
	}
	want := commitOne
	switch {
	case row.branch != nil:
		want, _ = row.branch(horizon)
	case row.moved != nil:
		want = commitTwo
	}
	if recorded := recordedImport(t, head.database); recorded != want {
		t.Errorf("after the outage the head's source records %s; want an import of %s", recorded, want)
	}
}

// refuseComponents makes the database refuse each write of a component, as a failure of the
// database during a projection; acceptComponents takes them again.
func refuseComponents(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create function refuse_the_components() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this write of the components';
		end $$;
		create trigger refuse_the_components before insert on components for each row execute function refuse_the_components();
	`); err != nil {
		t.Fatalf("make the database refuse the components: %v", err)
	}
}

func acceptComponents(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `drop function refuse_the_components() cascade`); err != nil {
		t.Fatalf("let the database take the components again: %v", err)
	}
}

// Path A: a read GitHub fails on the blob of note k of 47 at 0. The branch moves with no push at 1
// minute, to a commit where no note or one other note changed, and the head's retry at 15 minutes
// probes the blob, finds the moved head and meets a 503 on the .dispatch tree at that commit,
// which no read of the release before meets. The retry at 45 minutes takes the notes listing and
// the blobs the reads got. Where the read at 0 got no blob before the failed one (k = 1) and a note
// changed, nothing pays for that second 503: a named limit, pinned at exactly one request over the
// release before until its second hourly read (mutant-retry-5m-path-a breaks it).
func TestABranchThatMovesDuringAnOutageCostsNoMoreThanTheReleaseBeforeByItsHourlyRead(t *testing.T) {
	t.Parallel()
	for _, k := range []int{1, 2, 24, 47} {
		for _, changed := range []bool{false, true} {
			row := pathRow{
				name:      fmt.Sprintf("blob %d of 47, no note changed", k),
				arm:       fmt.Sprintf("path_a_blob_%d_unchanged", k),
				moved:     pathNotes(),
				fails:     faults(faultAt(0, blobOf(k)), faultAt(15*time.Minute, endsWith(commitTwo+":"+dispatchDir))),
				unchanged: !changed,
			}
			if changed {
				other := 47
				if k == 47 {
					other = 1
				}
				row.name, row.arm, row.moved = fmt.Sprintf("blob %d of 47, note %d changed", k, other), fmt.Sprintf("path_a_blob_%d_changed", k), withNoteChanged(other)
				if k == 1 {
					row.overUntil, row.overCharged, row.overTotal = 2, 1, 1
				}
			}
			t.Run(row.name, func(t *testing.T) { runPath(t, row) })
		}
	}
}

// Path B: a read GitHub fails on the blob of note k of 47 at 0, and a process of another build
// reads the source from 15 minutes on, as in a rolling deploy, while GitHub fails the .dispatch
// tree at 15 minutes. The retry by the other build takes the listings and blobs the read at 0 got,
// so it asks GitHub for no tree again and never meets that 503.
func TestARetryByAnotherBuildCostsNoMoreThanTheReleaseBeforeByItsHourlyRead(t *testing.T) {
	t.Parallel()
	for _, k := range []int{1, 2, 24, 47} {
		row := pathRow{
			name:      fmt.Sprintf("blob %d of 47", k),
			arm:       fmt.Sprintf("path_b_blob_%d", k),
			buildAt:   15 * time.Minute,
			fails:     faults(faultAt(0, blobOf(k)), faultAt(15*time.Minute, endsWith(commitOne+":"+dispatchDir))),
			unchanged: true,
		}
		t.Run(row.name, func(t *testing.T) { runPath(t, row) })
	}
}

// A read GitHub fails at 0 on the .dispatch tree, the notes tree or the first blob, and GitHub
// answers again after it. The branch moves with no push at 1 minute, to a commit where no note or
// the first note changed. The head's retry at 15 minutes probes the part at the commit the read
// failed at before it finds the moved head, and GitHub answers it, as it answers a tree or a blob
// the branch left. Where the moved commit does not hold that part, the probe costs one request the
// release before does not send: a named limit, pinned at its measured excess over the release
// before until its first hourly read (mutant-no-probe-left breaks it). The notes listing the probe
// got serves the moved commit where no note changed, and the first blob where its note did not
// change.
func TestAProbeOfAPartTheBranchLeftCostsNoMoreByTheReleaseBeforesHourlyRead(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		name, arm string
		matches   func(string) bool
	}{
		{"the .dispatch tree", "dispatch_tree", endsWith(commitOne + ":" + dispatchDir)},
		{"the notes tree", "notes_tree", endsWith(commitOne + ":" + SourceDir)},
		{"the first blob", "first_blob", blobOf(1)},
	} {
		for _, changed := range []bool{false, true} {
			row := pathRow{
				name:      part.name + ", no note changed",
				arm:       "probe_left_" + part.arm + "_unchanged",
				moved:     pathNotes(),
				fails:     faultAt(0, part.matches),
				unchanged: !changed,
			}
			if changed {
				row.name, row.arm, row.moved = part.name+", the first note changed", "probe_left_"+part.arm+"_changed", withNoteChanged(1)
			}
			if part.arm == "dispatch_tree" || changed {
				row.overUntil, row.overCharged, row.overTotal = 1, 1, 1
			}
			t.Run(row.name, func(t *testing.T) { runPath(t, row) })
		}
	}
}

// Each directory holds more than maxKeptEntries entries: 1,000 files that no read takes beside the
// notes, in .dispatch and in the notes folder, so a read keeps each listing filtered. A read by a
// process of one build fails on the first blob at 0; processes of another build read the source
// from 10 minutes on, as in a rolling deploy, while GitHub fails the .dispatch tree at 15 minutes.
// The retry by the other build takes both filtered listings the read at 0 kept, so it asks GitHub
// for no tree again, never meets that 503, and costs no more than the release before.
func TestAFilteredListingServesARetryByAnotherBuild(t *testing.T) {
	t.Parallel()
	for _, n := range []int{2, 47} {
		files := firstNotes(n)
		for pad := range 1000 {
			files[fmt.Sprintf("pad%04d.txt", pad)] = "padding\n"
		}
		row := pathRow{
			name:       fmt.Sprintf("%d notes", n),
			arm:        fmt.Sprintf("filtered_listing_%d_notes", n),
			files:      files,
			padding:    1000,
			firstBuild: "first-build",
			buildAt:    10 * time.Minute,
			fails:      faults(faultAt(0, blobOf(1)), faultAt(15*time.Minute, endsWith(commitOne+":"+dispatchDir))),
			unchanged:  true,
		}
		t.Run(row.name, func(t *testing.T) { runPath(t, row) })
	}
}

// A read GitHub fails on the .dispatch tree at 0, and the branch moves with no push at 1 minute to
// a commit of 100 other notes. The head's retry at 15 minutes probes the .dispatch tree at the
// commit the read failed at, finds the moved head and gets every part there, and the database
// refuses its projection, so the read keeps its claim (endRead). The read stores the parts it got
// under its claim: the probe made, no part failed. The read after the claim ends asks GitHub for
// the head alone: it probes no part again and asks for no tree or blob again. That read's head
// lookup is one charged request and one request in all more than the release before sends, whose
// reads the database did not fail, until the release before's second hourly read: a named limit,
// pinned at that measured excess.
func TestAReadTheDatabaseFailedKeepsThePartsItGot(t *testing.T) {
	t.Parallel()
	runPath(t, pathRow{
		name:      "100 notes at the moved commit",
		arm:       "database_failure",
		moved:     letteredNotes("b", 100),
		fails:     faultAt(0, endsWith(commitOne+":"+dispatchDir)),
		refuseAt:  15 * time.Minute,
		overUntil: 2, overCharged: 1, overTotal: 1,
	})
}

const (
	combinedOutageFirstHourlyRead  = time.Hour + 15*time.Minute + 10*time.Second
	combinedOutageSecondHourlyRead = 2*time.Hour + 15*time.Minute + 10*time.Second
)

func combinedOutageCheckpoints() [3]time.Duration {
	return [3]time.Duration{combinedOutageFirstHourlyRead, combinedOutageSecondHourlyRead - time.Second, combinedOutageSecondHourlyRead}
}

func replayCombinedOutage(t *testing.T, arm string, failProjection bool, extra func(*outage)) []timedRead {
	t.Helper()
	const recovery = 15*time.Minute + 5*time.Second
	o := newOutage(t, firstNotes(47), pathEnds(":"+dispatchDir))
	var reads []timedRead
	o.read(t, arm, &reads, 0, recovery, func() { pushImport(t, o.importer) })
	for at := time.Minute; at < combinedOutageSecondHourlyRead; at += time.Minute {
		ageReads(t, o.database, time.Minute)
		refusing := failProjection && at == 45*time.Minute
		if refusing {
			refuseComponents(t, o.database)
		}
		o.read(t, arm, &reads, at, recovery, func() {
			if at%time.Hour == 0 {
				o.importer.markStale(t.Context())
			}
			drainOwed(t, o.importer)
			if extra != nil && at == 55*time.Minute {
				extra(o)
			}
		})
		if refusing {
			var keptClaim bool
			err := o.database.Pool.QueryRow(t.Context(), `
				select read_claim is not null and last_commit is null from architecture_sources
				where project_key = 'CORE' and repo = $1`, archRepo).Scan(&keptClaim)
			if err != nil || !keptClaim {
				t.Fatalf("the rejected projection left claim held and commit empty = %t, %v; want both", keptClaim, err)
			}
			acceptComponents(t, o.database)
		}
	}
	if refused, commit := o.refused.Load(), recordedImport(t, o.database); refused != 2 || commit != commitOne {
		t.Fatalf("recovery saw %d refused requests and stored %q; want two refusals and %q", refused, commit, commitOne)
	}
	return reads
}

func checkCombinedOutageBudget(at time.Duration, got receipts, projectionFailed bool) error {
	// The release before recovered at 15m10s, then read the head hourly. Compare the same
	// 47-note replay on that release before changing either of these receipts.
	main := receipts{charged: 54, total: 58}
	if at >= combinedOutageSecondHourlyRead {
		main = receipts{charged: 55, total: 60}
	}
	ceiling := main
	if projectionFailed && at < combinedOutageSecondHourlyRead {
		ceiling.charged++
		ceiling.total += 2
	}
	if got.charged > ceiling.charged || got.total > ceiling.total {
		return fmt.Errorf("combined outage exceeds its request limit at %s: got %+v, main %+v, ceiling %+v",
			at, got, main, ceiling)
	}
	if projectionFailed && at >= combinedOutageSecondHourlyRead && got != main {
		return fmt.Errorf("combined outage did not match main at its second hourly read: got %+v, main %+v", got, main)
	}
	return nil
}

func TestATreeOutageThenARejectedProjectionStaysWithinTheRequestLimit(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name           string
		failProjection bool
	}{{"head_no_database_failure", false}, {"head_database_failure", true}} {
		t.Run(arm.name, func(t *testing.T) {
			reads := replayCombinedOutage(t, arm.name, arm.failProjection, nil)
			for _, at := range combinedOutageCheckpoints() {
				got := sentBy(reads, at)
				t.Logf("COMBINED_OUTAGE_RECEIPTS %s at=%s charged=%d total=%d", arm.name, at, got.charged, got.total)
				if err := checkCombinedOutageBudget(at, got, arm.failProjection); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func combinedOutageExtraHead(t *testing.T, o *outage) {
	t.Helper()
	token, err := o.importer.github.Token(t.Context(), o.fake.installationID)
	if err != nil {
		t.Fatalf("get the fixture's installation token: %v", err)
	}
	if _, err := o.importer.github.Ref(t.Context(), token, "legion", "arch", "main"); err != nil {
		t.Fatalf("send the extra branch-head lookup: %v", err)
	}
}

func TestACombinedOutageBudgetRejectsAnExtraGitHubRead(t *testing.T) {
	t.Parallel()
	for _, control := range []struct {
		name string
		send func(*testing.T, *outage)
		want receipts
	}{
		{"extra_head", combinedOutageExtraHead, receipts{charged: 56, total: 61}},
		{"extra_installation", func(t *testing.T, o *outage) {
			if _, err := o.importer.github.Installation(t.Context(), "legion", "arch"); err != nil {
				t.Fatalf("send the extra App installation lookup: %v", err)
			}
		}, receipts{charged: 55, total: 61}},
	} {
		t.Run(control.name, func(t *testing.T) {
			reads := replayCombinedOutage(t, control.name, true, func(o *outage) { control.send(t, o) })
			for _, at := range combinedOutageCheckpoints() {
				got := sentBy(reads, at)
				t.Logf("COMBINED_OUTAGE_RECEIPTS %s at=%s charged=%d total=%d", control.name, at, got.charged, got.total)
				if err := checkCombinedOutageBudget(at, got, true); got != control.want || err == nil {
					t.Fatalf("extra request at %s gave %+v, %v; want %+v and a rejected budget", at, got, err, control.want)
				}
			}
		})
	}
}

// The branch leaves A for B and comes back to A, and no push of either move reaches the importer.
// A read GitHub fails on the last of A's 100 blobs at 0. The branch moves to B, of 100 other notes,
// at 10 minutes, and back to A at 20 minutes. The head's retry at 15 minutes probes A's last blob,
// finds B and fails on B's last blob, so the parts then hold B's listing and blobs alone; its retry
// at 45 minutes finds A again and reads A whole. A named limit: from the release before's first
// hourly read on, the head sends GitHub at most one full read of A more than the release before
// (its head lookup, both trees and A's 100 blobs: 103 charged requests, and 104 in all with the
// installation lookup), and GitHub answers the head at most twice for any tree or blob. Each of
// these requests but the installation lookup is charged to the installation token of the source's
// repository.
func TestABranchThatLeavesAndComesBackCostsAtMostOneReadOfItMore(t *testing.T) {
	t.Parallel()
	a, b := letteredNotes("a", 100), letteredNotes("b", 100)
	runPath(t, pathRow{
		name:  "A, then B, then A",
		arm:   "a_b_a",
		files: a,
		branch: func(at time.Duration) (string, map[string]string) {
			if at >= 10*time.Minute && at < 20*time.Minute {
				return commitTwo, b
			}
			return commitOne, a
		},
		fails:     faults(faultAt(0, blobNamed("a100.md")), faultAt(15*time.Minute, blobNamed("b100.md"))),
		answers:   2,
		allowance: &receipts{charged: 103, total: 104},
	})
}

// mainDue is exact main's due rule (26d0ff81 importer.go:144-148, with syncCover an hour,
// ticker.go:17): main's pass reads a source unless the push intake's hold is live and the source's
// last read succeeded within the hour, or its last read refused the notes and it ever succeeded (a
// refusal sets succeeded_at to '-infinity').
const mainDue = `select not coalesce(
	((succeeded_at = last_sync_at and last_sync_at > now() - interval '1 hour')
	 or (failed_tree_at = last_sync_at and succeeded_at is not null))
	and exists (select 1 from duty_holds where name = $1 and expires_at > now()),
	false)
	from architecture_sources where project_key = 'CORE' and repo = $2`

// A named limit, the refusal path: notes that main and the head refuse (two notes of one component
// id), with the push intake's hold live. GitHub answers the .dispatch tree at 0 with a 503, and the
// notes tree at 15 minutes, the time of the head's first retry and of no pass of main's, with a 503.
// The head reads at the push, at 15 minutes (its probe of the .dispatch tree, the head lookup and
// the notes tree, which fails) and at its next retry, 45 minutes, which refuses the notes. Main
// reads at the push and at its first pass, which refuses them, and at no pass after: the release
// before's stand-in reads at each pass of main's while main's due rule (mainDue) holds on its row.
// Through main's hourly read at 1 hour 15 minutes 10 seconds and through 24 hours, with 2 notes and
// with 47, every 5 minutes and on the slow pass, the head sends GitHub exactly 2 charged requests
// more than main (the notes tree's 503 and one more head lookup, on the installation token of the
// source's repository) and 3 more in all (one more installation lookup, on the App's JWT).
func TestARefusalAfterAnOutageOnTheHeadsRetryCostsTheNamedLimit(t *testing.T) {
	t.Parallel()
	const horizon = 24 * time.Hour
	const hourlyRead = time.Hour + 15*time.Minute + 10*time.Second
	for _, n := range []int{2, 47} {
		t.Run(fmt.Sprintf("%d notes", n), func(t *testing.T) {
			files := firstNotes(n - 2)
			maps.Copy(files, unparsableFiles())
			fails := faults(faultAt(0, endsWith(commitOne+":"+dispatchDir)), faultAt(15*time.Minute, endsWith(commitOne+":"+SourceDir)))
			source := func() (*outage, *atomic.Int64) {
				var now atomic.Int64
				o := newOutage(t, files, func(r *http.Request) bool { return fails(time.Duration(now.Load()), r.URL.Path) })
				o.fake.blobShaFollowsContent = true
				holdPushIntake(t, o.importer, o.database)
				return o, &now
			}
			refused := func(what string, database *store.Store) {
				t.Helper()
				if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
					t.Fatalf("%s records %s; want the refusal of the notes", what, recorded)
				}
			}
			always := horizon + time.Hour
			head, headNow := source()
			var headReads []timedRead
			head.read(t, "refusal_head", &headReads, 0, always, func() { pushImport(t, head.importer) })
			for at := time.Duration(0); at < horizon; {
				step := time.Minute
				if at >= 2*time.Hour {
					step = time.Hour
				}
				at += step
				ageReads(t, head.database, step)
				headNow.Store(int64(at))
				head.read(t, "refusal_head", &headReads, at, always, func() {
					if at%time.Hour == 0 {
						head.importer.markStale(context.Background())
					}
					drainOwed(t, head.importer)
				})
			}
			if head.refused.Load() < 2 {
				t.Fatalf("GitHub refused %d of the head's requests; want the 503s at 0 and at 15 minutes", head.refused.Load())
			}
			refused("the head's source", head.database)
			for _, model := range []struct {
				name         string
				first, every time.Duration
			}{{"every_5_minutes", 5 * time.Minute, 5 * time.Minute}, {"slow_pass_15_minutes", 15*time.Minute + 10*time.Second, 15 * time.Minute}} {
				before, beforeNow := source()
				var beforeReads []timedRead
				previous := time.Duration(0)
				pass := func(at time.Duration) {
					ageReads(t, before.database, at-previous)
					previous = at
					if at > 0 {
						var due bool
						if err := before.database.Pool.QueryRow(context.Background(), mainDue, before.importer.PushIntakeHold, archRepo).Scan(&due); err != nil {
							t.Fatalf("read main's due rule at %s: %v", at, err)
						}
						if !due {
							return
						}
					}
					beforeNow.Store(int64(at))
					if _, err := before.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
						t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
					}
					before.read(t, "refusal_release_before_"+model.name, &beforeReads, at, always, func() { pushImport(t, before.importer) })
				}
				pass(0)
				for at := model.first; at <= horizon; at += model.every {
					pass(at)
				}
				if len(beforeReads) < 2 {
					t.Fatalf("the release before (%s) read %d times; want the push and main's first pass", model.name, len(beforeReads))
				}
				refused("the release before's source", before.database)
				for _, end := range []time.Duration{hourlyRead, horizon} {
					h, b := sentBy(headReads, end), sentBy(beforeReads, end)
					t.Logf("P3_REFUSAL_PIN notes=%d model=%s through=%s head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d release_before_reads=%d",
						n, model.name, end, h.charged, h.total, b.charged, b.total, len(beforeReads))
					if h.charged-b.charged != 2 || h.total-b.total != 3 {
						t.Errorf("through %s the head sent GitHub %+v and the release before (%s) %+v; want exactly 2 charged and 3 in all more, the refusal path's named limit",
							end, h, model.name, b)
					}
				}
			}
		})
	}
}

// The rule a large listing keeps its entries by (keptEntry) takes every entry a read of this build
// takes (keepRule) and leaves out the files no read takes, so a listing kept by it serves the reads
// of every build that names the same rule (keptRule) and stays bounded.
func TestTheKeptRuleHoldsEveryEntryAReadTakes(t *testing.T) {
	t.Parallel()
	names := []string{archSubdirName, cichecks.FileName, "api.md", "API.MD", "n01.md", "notes.md.txt", "readme",
		"spec.yaml", "pad0000.txt", ".md", "architecture.md", "ci-checks.yaml.md"}
	kinds := []notes.Kind{notes.KindOther, notes.KindFile, notes.KindSymlink, notes.KindDirectory}
	for _, dir := range []string{dispatchDir, SourceDir} {
		taken := 0
		for _, name := range names {
			for _, kind := range kinds {
				if !keepRule(dir)(name, kind) {
					continue
				}
				taken++
				if !keptEntry(dir)(name, kind) {
					t.Errorf("a read takes %s (kind %d) from %s, and the kept rule %s leaves it out", name, kind, dir, keptRule)
				}
			}
		}
		if taken == 0 {
			t.Errorf("a read takes no entry of the names %v from %s; want some, or the check sees nothing", names, dir)
		}
		if keptEntry(dir)("pad0000.txt", notes.KindFile) {
			t.Errorf("the kept rule %s takes pad0000.txt from %s; want it left out, as no read takes it", keptRule, dir)
		}
	}
}
