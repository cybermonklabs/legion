//go:build spellingjob

package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of c-round-trip that run through the server's routes in a build Job with production's
// CPU and memory limits: crafted writes beside an issue read, a document read, a write with no
// candidate and a read of a room that keeps no rendering; and a comment on an issue while a crafted
// write of it spells. Each write prints one line `JOBROW <row> key=value ...` as docs' rows do. They
// run at their full size where SPELLINGJOB_FULL=1, and reduced otherwise.

func jobFull() bool { return os.Getenv("SPELLINGJOB_FULL") == "1" }

// cgroupLimits is the container's CPU and memory limits as cgroup v2 (else v1) holds them.
func cgroupLimits() (cpu, memory string) {
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	cpu, memory = read("/sys/fs/cgroup/cpu.max"), read("/sys/fs/cgroup/memory.max")
	if cpu == "" {
		if quota := read("/sys/fs/cgroup/cpu/cpu.cfs_quota_us"); quota != "" {
			cpu = quota + " " + read("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
		}
	}
	if memory == "" {
		memory = read("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	}
	return orNone(cpu, "none"), orNone(memory, "none")
}

func orNone(value, none string) string {
	if value == "" {
		return none
	}
	return value
}

// jobNode is the machine a row runs on: the node name the Job's environment gives (NODE_NAME) and
// the CPU model /proc/cpuinfo names, "-" for either it lacks.
func jobNode() string {
	model := ""
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if key, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "model name" {
				model = strings.TrimSpace(value)
				break
			}
		}
	}
	return orNone(os.Getenv("NODE_NAME"), "-") + ", " + orNone(model, "-")
}

// placesOf is the places a document service of this container runs (docs' spellPlaceCapacity):
// half its CPU limit rounded up, at least one.
func placesOf() int {
	cpu, _ := cgroupLimits()
	limit := runtime.NumCPU()
	if fields := strings.Fields(cpu); len(fields) == 2 && fields[0] != "max" && fields[0] != "-1" {
		quota, errQuota := strconv.ParseInt(fields[0], 10, 64)
		period, errPeriod := strconv.ParseInt(fields[1], 10, 64)
		if errQuota == nil && errPeriod == nil && quota > 0 && period > 0 {
			limit = int((quota + period - 1) / period)
		}
	}
	return max(limit/2, 1)
}

// jobSpelling is one spelling a write's run kept (docs.SpellingsForTest).
type jobSpelling struct {
	artifactID, path string
	spelling         pmdoc.DocumentSpelling
	at               time.Time
}

type jobHold struct {
	run        docs.OwnerLockRunForTest
	start, end time.Time
}

type jobRequestKey struct{}

// jobRecord is the owner-lock holds of writes under a spelling run and the spellings their runs
// kept, from recordJob to the test's end.
type jobRecord struct {
	mu        sync.Mutex
	holds     []jobHold
	spellings []jobSpelling
}

func recordJob(t *testing.T) *jobRecord {
	t.Helper()
	record := &jobRecord{}
	restoreHolds := docs.OwnerLockHoldsForTest(func(run docs.OwnerLockRunForTest, start, end time.Time) {
		record.mu.Lock()
		record.holds = append(record.holds, jobHold{run: run, start: start, end: end})
		record.mu.Unlock()
	})
	restoreSpellings := docs.SpellingsForTest(func(artifactID, path string, spelling pmdoc.DocumentSpelling) {
		record.mu.Lock()
		record.spellings = append(record.spellings, jobSpelling{artifactID, path, spelling, time.Now()})
		record.mu.Unlock()
	})
	testcleanup.Add(t, func() {
		restoreSpellings()
		restoreHolds()
	})
	return record
}

func (r *jobRecord) take() ([]jobHold, []jobSpelling) {
	r.mu.Lock()
	defer r.mu.Unlock()
	holds, spellings := r.holds, r.spellings
	r.holds, r.spellings = nil, nil
	return holds, spellings
}

func summed(holds []jobHold) time.Duration {
	var total time.Duration
	for _, hold := range holds {
		total += hold.end.Sub(hold.start)
	}
	return total
}

func requestHolds(holds []jobHold, request string) []jobHold {
	var own []jobHold
	for _, hold := range holds {
		if hold.run.ID != 0 && hold.run.SettlementArtifactID == "" && hold.run.Context != nil && hold.run.Context.Value(jobRequestKey{}) == request {
			own = append(own, hold)
		}
	}
	return own
}

func settlementHolds(holds []jobHold, artifactID string) []jobHold {
	var own []jobHold
	for _, hold := range holds {
		if hold.run.ID != 0 && hold.run.SettlementArtifactID == artifactID {
			own = append(own, hold)
		}
	}
	return own
}

func checkMainHold(holds []jobHold, main time.Duration) error {
	if len(holds) == 0 {
		return errors.New("the crafted write recorded no owner-lock hold")
	}
	if held := summed(holds); held > main+250*time.Millisecond {
		return fmt.Errorf("the crafted write held its owner lock %s in all, past main's %s for the same write and 250 ms", held, main)
	}
	return nil
}

// mainHold is main's owner-lock hold for the write a row names, as SPELLINGJOB_MAIN_HOLDS gives it
// ("name=ms,name=ms"). It is measured at main on the machine the row runs on, so a row that holds
// its write to main's hold and 250 ms fails without it. NaN would pass the comparison, and the
// allowance must not overflow the parsed duration.
func mainHold(t *testing.T, name string) time.Duration {
	t.Helper()
	for _, pair := range strings.Split(os.Getenv("SPELLINGJOB_MAIN_HOLDS"), ",") {
		if key, value, ok := strings.Cut(pair, "="); ok && key == name {
			hold, ok := parseMainHold(value)
			if !ok {
				t.Fatalf("SPELLINGJOB_MAIN_HOLDS gives main's hold of %s as %q, want a positive duration in milliseconds with 250 ms headroom", name, value)
			}
			return hold
		}
	}
	t.Fatalf("SPELLINGJOB_MAIN_HOLDS gives no hold of main's for %s: measure it at main on this machine", name)
	return 0
}

func parseMainHold(raw string) (time.Duration, bool) {
	ms, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	ns := ms * float64(time.Millisecond)
	if err != nil || !(ns >= 1) || ns >= float64(math.MaxInt64) {
		return 0, false
	}
	hold := time.Duration(ns)
	return hold, hold > 0 && hold <= time.Duration(math.MaxInt64)-250*time.Millisecond
}

// printRow prints one write's line: its path, its run's spellings' work, bound, stop and hold, its
// server time, its owner-lock holds summed, and the process's and container's limits.
func printRow(row, path string, took time.Duration, holds []jobHold, spellings []jobSpelling, extra ...string) {
	var works, bounds, atStop []string
	stopped, held := false, false
	for _, s := range spellings {
		works = append(works, strconv.FormatUint(s.spelling.Work, 10))
		bounds = append(bounds, strconv.FormatUint(s.spelling.Bound, 10))
		if s.spelling.Stopped {
			atStop = append(atStop, strconv.FormatUint(s.spelling.Work, 10))
		}
		stopped = stopped || s.spelling.Stopped
		held = held || s.spelling.Held != nil
	}
	list := func(values []string) string {
		if len(values) == 0 {
			return "-"
		}
		return strings.Join(values, ",")
	}
	cpu, memory := cgroupLimits()
	fmt.Printf("JOBROW %s path=%s unit=bytes work=%s bound=%s unit_at_stop=%s stopped=%t held=%t spellings=%d time_ms=%.1f holds_ms=%.1f holds=%d gomaxprocs=%d gomemlimit=%q cpu_max=%q memory_max=%q node=%q full=%t %s\n",
		row, path, list(works), list(bounds), list(atStop), stopped, held, len(spellings),
		float64(took.Microseconds())/1000, float64(summed(holds).Microseconds())/1000, len(holds),
		runtime.GOMAXPROCS(0), os.Getenv("GOMEMLIMIT"), cpu, memory, jobNode(), jobFull(), strings.Join(extra, " "))
}

// referencesTitle is a title written in the references rung's double quotes.
var referencesTitle = regexp.MustCompile(`\(https://u\.test "([^"]*)"\)`)

// seedlessCrafted is the 300-node document's markdown as an upload carries it with its candidates
// in spellings that seed nothing, as docs' seedlessUpload writes it: the paragraph's spelling with
// no work bound standing, which a document padded with plain paragraphs gives it, its titles in
// single quotes, then the paragraph after it.
func seedlessCrafted(t *testing.T) string {
	t.Helper()
	crafted := pmdoctest.CraftedDocument()
	const sentinel = "Seedless sentinel."
	padded := []*pmdoc.Node{crafted.Children[0], {Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: sentinel}}}}
	for range 2400 {
		padded = append(padded, pmdoctest.PlainParagraph())
	}
	doc := &pmdoc.Node{Type: "doc", Children: padded}
	pmdoc.EnsureBlockIDs(doc)
	spelling, err := pmdoc.Form{}.Spell(doc)
	if err != nil || spelling.Stopped {
		t.Fatalf("the padded spelling of the crafted paragraph: stopped %t, %v", spelling.Stopped, err)
	}
	cut := strings.Index(spelling.Markdown, "\n\n"+sentinel+"\n")
	if cut < 0 {
		t.Fatal("the padded spelling lost its sentinel")
	}
	return referencesTitle.ReplaceAllString(spelling.Markdown[:cut], `(https://u.test '$1')`) + "\n\nafter\n"
}

// misreadingTitle is a link title whose first choice reads back as another tree, which a later rung
// spells: a real-shaped block that does not read back at its first reading.
const misreadingTitle = "a\n<span>\n+ b"

// jobServer is a server whose document service settles a browser's write after settle and admits a
// browser's socket by the person its header names (browserDocumentServerLoggingTo), with an issue.
func jobServer(t *testing.T, settle time.Duration) (http.Handler, *docs.Service, model.Issue) {
	t.Helper()
	var service *docs.Service
	handler, _, _, _ := newInteractionServer(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Settle: settle, MarkWait: 50 * time.Millisecond, Identity: headerIdentity(database)})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	return handler, service, createArtifactIssue(t, handler)
}

// servedTimed answers request through handler, timed.
func servedTimed(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, time.Duration) {
	recorder := httptest.NewRecorder()
	started := time.Now()
	handler.ServeHTTP(recorder, request)
	return recorder, time.Since(started)
}

// awaitIdle waits until the document service runs and arms no settlement and every room's updates
// have landed.
func awaitIdle(t *testing.T, service *docs.Service) {
	t.Helper()
	testwait.Until(t, "the document service to settle every room", func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := service.IdleForTest(ctx)
		return fmt.Sprint(err), err == nil
	})
}

// mostOverlapping is the most of spans, each one document's, that cover one moment: spans of one
// document merge first, since one document's writes spell one after another.
func mostOverlapping(spans map[string][][2]time.Time) int {
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, own := range spans {
		sort.Slice(own, func(i, j int) bool { return own[i][0].Before(own[j][0]) })
		var merged [][2]time.Time
		for _, span := range own {
			if len(merged) > 0 && !span[0].After(merged[len(merged)-1][1]) {
				merged[len(merged)-1][1] = maxTime(merged[len(merged)-1][1], span[1])
				continue
			}
			merged = append(merged, span)
		}
		for _, span := range merged {
			edges = append(edges, edge{span[0], 1}, edge{span[1], -1})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].at.Equal(edges[j].at) {
			return edges[i].delta < edges[j].delta
		}
		return edges[i].at.Before(edges[j].at)
	})
	most, now := 0, 0
	for _, e := range edges {
		now += e.delta
		most = max(most, now)
	}
	return most
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// browserTree writes tree as the whole of artifactID's live document through a browser peer that
// stays connected, as an open editor does.
func browserTree(t *testing.T, service *docs.Service, artifactID string, tree *pmdoc.Node) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, service, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(current *pmdoc.Node) error {
		current.Children = tree.Children
		return nil
	})
	peer.barrier(t)
	return peer
}

// Twice as many crafted writes as the places, and four more, at once, half through the room and
// half as uploads, beside an issue read, a document read, a write of a document with no candidate
// and a read of a room holding a block that misreads at its first reading. Every spelling is slowed
// by 1 s within its place (pmdoc.SlowSpellingsForTest), so the second each crafted write's spelling
// waits is a span in which it holds a place: no moment holds more of those spans than the places.
// No write is refused, each read of a room that keeps a rendering answers within 1 s, and the read
// of the room that keeps none reads back as its tree, its time recorded.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: docs.SpellingsForTest, docs.OwnerLockHoldsForTest).
func TestJobRowCraftedWritesBesideReads(t *testing.T) {
	record := recordJob(t)
	handler, service, issue := jobServer(t, 300*time.Millisecond)
	places := placesOf()
	crafted := 2*places + 4
	upload := seedlessCrafted(t)
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"

	plain := uploadIssueDocument(t, handler, issue.Key, "plain.md", "Plain.\n\nText.\n")
	browserTree(t, service, plain.ID, &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Plain, typed."}}},
	}})
	misread := uploadIssueDocument(t, handler, issue.Key, "misread.md", "Intro.\n")
	misreadTree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "},
			{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(misreadingTitle)}}}}}}},
	}}
	pmdoc.EnsureBlockIDs(misreadTree)
	misreadPeer := connectBrowserPeer(t, service, misread.ID)
	testcleanup.Add(t, misreadPeer.close)
	var rooms []string
	var roomPeers []*syncedPeer
	for index := range crafted / 2 {
		artifact := uploadIssueDocument(t, handler, issue.Key, fmt.Sprintf("room-%d.md", index), "Start.\n")
		rooms = append(rooms, artifact.ID)
		roomPeers = append(roomPeers, connectBrowserPeer(t, service, artifact.ID))
		testcleanup.Add(t, roomPeers[index].close)
	}
	awaitIdle(t, service)
	var uploads []*http.Request
	for index := range crafted - crafted/2 {
		uploads = append(uploads, newDispatchRequest(t, http.MethodPost, owner, map[string]any{
			"name": fmt.Sprintf("upload-%d.md", index), "content": upload,
		}, "alice"))
	}
	issueRead := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	documentRead := newDispatchRequest(t, http.MethodGet, "/api/v1/artifacts/"+plain.ID+"/text", nil, "alice")
	noCandidate := newDispatchRequest(t, http.MethodPost, owner, map[string]any{"name": "no-candidate.md", "content": "No candidate.\n"}, "alice")
	misreadRead := newDispatchRequest(t, http.MethodGet, "/api/v1/artifacts/"+misread.ID+"/text", nil, "alice")
	record.take()

	const slowed = time.Second
	restore := pmdoc.SlowSpellingsForTest(slowed)
	defer restore()
	type answer struct {
		name     string
		response *httptest.ResponseRecorder
		took     time.Duration
	}
	answers := make(chan answer, len(uploads)+4)
	var writes sync.WaitGroup
	for index, request := range uploads {
		writes.Go(func() {
			response, took := servedTimed(handler, request)
			answers <- answer{fmt.Sprintf("upload-%d", index), response, took}
		})
	}
	for _, peer := range roomPeers {
		peer.edit(t, func(current *pmdoc.Node) error {
			current.Children = pmdoctest.CraftedDocument().Children
			return nil
		})
	}
	// The commit of a block that misreads at its first reading leaves the room no rendering until
	// its settlement, which waits for a place behind the crafted writes, versions it. The reads
	// start once the crafted writes hold every place, so each runs beside them.
	misreadPeer.edit(t, func(current *pmdoc.Node) error {
		current.Children = misreadTree.Children
		return nil
	})
	misreadPeer.barrier(t)
	testwait.Eventually(t, "the crafted writes holding every place", func() bool {
		held, capacity := service.SpellPlacesHeldForTest()
		return held == capacity
	})
	for name, request := range map[string]*http.Request{"issue-read": issueRead, "document-read": documentRead, "no-candidate-write": noCandidate, "misread-room-read": misreadRead} {
		writes.Go(func() {
			response, took := servedTimed(handler, request)
			answers <- answer{name, response, took}
		})
	}
	writes.Wait()
	awaitIdle(t, service)
	restore()
	close(answers)
	holds, spellings := record.take()

	byName := map[string]answer{}
	for got := range answers {
		if got.response.Code >= 300 {
			t.Fatalf("%s answered %d: %s", got.name, got.response.Code, got.response.Body.String())
		}
		byName[got.name] = got
	}
	for _, name := range []string{"issue-read", "document-read"} {
		if byName[name].took > time.Second {
			t.Fatalf("the %s took %s, past the 1 s of a read of a room that keeps a rendering", name, byName[name].took)
		}
	}
	text := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, byName["misread-room-read"].response).Markdown
	back, err := pmdoc.ParseRendering(text)
	if err != nil || !back.Equal(misreadPeerTree(t, misreadPeer)) {
		t.Fatalf("the read of the room that keeps no rendering answered %q, which reads otherwise than its tree (%v)", text, err)
	}
	spans := map[string][][2]time.Time{}
	for _, s := range spellings {
		spans[s.artifactID] = append(spans[s.artifactID], [2]time.Time{s.at.Add(-slowed), s.at})
	}
	most := mostOverlapping(spans)
	if most > places {
		t.Fatalf("%d crafted writes held a place at once, want at most the %d places", most, places)
	}
	for _, id := range rooms {
		stored := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id+"/text", nil, "alice")
		if stored.Code != http.StatusOK || strings.Contains(stored.Body.String(), "Start.") {
			t.Fatalf("the room write of %s was not stored: %d %s", id, stored.Code, stored.Body.String())
		}
	}
	for name, got := range byName {
		printRow("crafted-beside-reads", name, got.took, nil, nil, fmt.Sprintf("status=%d", got.response.Code))
	}
	printRow("crafted-beside-reads", "all-crafted", 0, holds, spellings,
		fmt.Sprintf("places=%d crafted=%d most_holding=%d slowed_ms=%d", places, crafted, most, slowed.Milliseconds()))
}

// misreadPeerTree is the browser peer's tree, which its room holds.
func misreadPeerTree(t *testing.T, peer *syncedPeer) *pmdoc.Node {
	t.Helper()
	peer.barrier(t)
	tree, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	return pmdoc.StripAnchorMarks(tree)
}

// A crafted write of an issue, through the room and as an upload replacing a crafted document of
// the issue whose open room keeps no rendering, and a comment on the same issue posted while the
// write spells, every spelling slowed by 2.5 s within its place so that it does: the comment is
// stored within 2 s, and the crafted write's owner-lock holds, summed, are at most 250 ms longer
// than main holds its lock for the same write (SPELLINGJOB_MAIN_HOLDS' comment/room and
// comment/upload), which the row prints beside them.
//
//nolint:paralleltest // it slows every spelling of the process (pmdoc.SlowSpellingsForTest) and records every spelling and owner-lock hold of it (recordJob: docs.SpellingsForTest, docs.OwnerLockHoldsForTest).
func TestJobRowACommentWhileACraftedWriteSpells(t *testing.T) {
	record := recordJob(t)
	const slowed = 2500 * time.Millisecond
	comment := func(t *testing.T, handler http.Handler, service *docs.Service, key string) <-chan timedAnswer {
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A comment while the write spells."}, "alice")
		request = request.WithContext(context.WithValue(request.Context(), jobRequestKey{}, "comment"))
		answered := make(chan timedAnswer, 1)
		go func() {
			if err := testwait.InHelper("the comment row", "the crafted write holding its place", func() bool {
				held, _ := service.SpellPlacesHeldForTest()
				return held > 0
			}); err != nil {
				answered <- timedAnswer{err: err}
				return
			}
			response, took := servedTimed(handler, request)
			answered <- timedAnswer{response: response, took: took}
		}()
		return answered
	}
	requireComment := func(t *testing.T, got timedAnswer) {
		t.Helper()
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.response.Code != http.StatusCreated || got.took > 2*time.Second {
			t.Fatalf("the comment answered %d after %s, want it stored within 2 s: %s", got.response.Code, got.took, got.response.Body.String())
		}
	}
	requireMainHold := func(t *testing.T, name string, write []jobHold) string {
		t.Helper()
		mainHeld := mainHold(t, name)
		if err := checkMainHold(write, mainHeld); err != nil {
			t.Error(err)
		}
		return fmt.Sprintf("main_hold_ms=%.1f", float64(mainHeld.Microseconds())/1000)
	}

	t.Run("room", func(t *testing.T) {
		handler, service, issue := jobServer(t, 300*time.Millisecond)
		artifact := uploadIssueDocument(t, handler, issue.Key, "room.md", "Start.\n")
		peer := connectBrowserPeer(t, service, artifact.ID)
		testcleanup.Add(t, peer.close)
		awaitIdle(t, service)
		var once sync.Once
		var settleStart, settleEnd time.Time
		service.BeforeSettleStartForTest(func(string) {
			once.Do(func() { settleStart = time.Now() })
		})
		service.AfterSettleVersionWriteForTest(func(string) error {
			settleEnd = time.Now()
			return nil
		})
		answered := comment(t, handler, service, issue.Key)
		record.take()
		restore := pmdoc.SlowSpellingsForTest(slowed)
		defer restore()
		peer.edit(t, func(current *pmdoc.Node) error {
			current.Children = pmdoctest.CraftedDocument().Children
			return nil
		})
		got := <-answered
		awaitIdle(t, service)
		restore()
		holds, spellings := record.take()
		requireComment(t, got)
		write, other := settlementHolds(holds, artifact.ID), requestHolds(holds, "comment")
		if len(other) == 0 {
			t.Fatal("the comment recorded no owner-lock hold under its request identity")
		}
		var own []jobSpelling
		for _, spelling := range spellings {
			if spelling.artifactID == artifact.ID && (spelling.path == "settlement" || spelling.path == "settlement-repair") {
				own = append(own, spelling)
			}
		}
		printRow("comment-while-spelling", "room", settleEnd.Sub(settleStart), write, own, fmt.Sprintf("slowed_ms=%d", slowed.Milliseconds()), requireMainHold(t, "comment/room", write))
		printRow("comment-while-spelling", "comment", got.took, other, nil)
	})
	t.Run("upload", func(t *testing.T) {
		handler, service, issue := jobServer(t, 300*time.Millisecond)
		markdown := seedlessCrafted(t)
		artifact := uploadIssueDocument(t, handler, issue.Key, "crafted.md", markdown)
		peer := connectBrowserPeer(t, service, artifact.ID)
		testcleanup.Add(t, peer.close)
		awaitIdle(t, service)
		owner := "/api/v1/issues/" + issue.Key + "/artifacts"
		request := newDispatchRequest(t, http.MethodPost, owner, map[string]any{
			"name": "crafted.md", "content": markdown + "\nReplaced.\n",
			"precondition": uploadBaseNamed(t, handler, owner, "crafted.md"),
		}, "alice")
		request = request.WithContext(context.WithValue(request.Context(), jobRequestKey{}, "upload"))
		answered := comment(t, handler, service, issue.Key)
		record.take()
		restore := pmdoc.SlowSpellingsForTest(slowed)
		defer restore()
		response, took := servedTimed(handler, request)
		got := <-answered
		awaitIdle(t, service)
		restore()
		holds, spellings := record.take()
		if response.Code != http.StatusCreated {
			t.Fatalf("the upload answered %d: %s", response.Code, response.Body.String())
		}
		requireComment(t, got)
		write, other := requestHolds(holds, "upload"), requestHolds(holds, "comment")
		if len(other) == 0 {
			t.Fatal("the comment recorded no owner-lock hold under its request identity")
		}
		var own []jobSpelling
		for _, s := range spellings {
			if s.artifactID == artifact.ID && s.path != "settlement" && s.path != "settlement-repair" {
				own = append(own, s)
			}
		}
		printRow("comment-while-spelling", "upload", took, write, own, fmt.Sprintf("slowed_ms=%d", slowed.Milliseconds()), requireMainHold(t, "comment/upload", write))
		printRow("comment-while-spelling", "comment", got.took, other, nil)
	})
}

// timedAnswer is a request's answer and how long it took, or err where the request was never made.
type timedAnswer struct {
	response *httptest.ResponseRecorder
	took     time.Duration
	err      error
}

//nolint:paralleltest // it installs the process-wide spelling and owner-lock observers.
func TestJobHoldIdentityThroughRequestsAndSettlement(t *testing.T) {
	record := recordJob(t)
	handler, service, issue := jobServer(t, 300*time.Millisecond)
	artifact := uploadIssueDocument(t, handler, issue.Key, "plain.md", "Before.\n")
	peer := connectBrowserPeer(t, service, artifact.ID)
	testcleanup.Add(t, peer.close)
	awaitIdle(t, service)
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	request := newDispatchRequest(t, http.MethodPost, owner, map[string]any{
		"name": "plain.md", "content": "After.\n",
		"precondition": uploadBaseNamed(t, handler, owner, "plain.md"),
	}, "alice")
	request = request.WithContext(context.WithValue(request.Context(), jobRequestKey{}, "upload"))
	comment := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Plain comment."}, "alice")
	comment = comment.WithContext(context.WithValue(comment.Context(), jobRequestKey{}, "comment"))
	record.take()
	response, _ := servedTimed(handler, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("the plain upload answered %d: %s", response.Code, response.Body.String())
	}
	response, _ = servedTimed(handler, comment)
	if response.Code != http.StatusCreated {
		t.Fatalf("the plain comment answered %d: %s", response.Code, response.Body.String())
	}
	peer.edit(t, func(current *pmdoc.Node) error {
		current.Children = []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "After, typed."}}}}
		return nil
	})
	peer.barrier(t)
	awaitIdle(t, service)
	holds, spellings := record.take()
	write, other, settled := requestHolds(holds, "upload"), requestHolds(holds, "comment"), settlementHolds(holds, artifact.ID)
	if len(write) == 0 || len(other) == 0 || len(settled) == 0 {
		t.Fatalf("request/settlement attribution lost holds: upload=%d comment=%d settlement=%d", len(write), len(other), len(settled))
	}
	if write[0].run.ID == other[0].run.ID || write[0].run.ID == settled[0].run.ID || other[0].run.ID == settled[0].run.ID {
		t.Fatalf("different writes shared a run identity: upload=%d comment=%d settlement=%d", write[0].run.ID, other[0].run.ID, settled[0].run.ID)
	}
	if len(spellings) != 0 {
		t.Fatalf("the noncandidate writes kept %d spellings, want none", len(spellings))
	}
	invalid := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": ""}, "alice")
	invalid = invalid.WithContext(context.WithValue(invalid.Context(), jobRequestKey{}, "invalid-comment"))
	response, _ = servedTimed(handler, invalid)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("the empty comment answered %d: %s", response.Code, response.Body.String())
	}
	holds, _ = record.take()
	if own := requestHolds(holds, "invalid-comment"); len(own) != 0 {
		t.Fatalf("the refused comment acquired %d owner-lock holds", len(own))
	}
}

func TestCommentRowAttributesOverlappingRequestsByIdentity(t *testing.T) {
	t.Parallel()
	at := time.Unix(0, 0)
	uploadContext := context.WithValue(t.Context(), jobRequestKey{}, "upload")
	commentContext := context.WithValue(t.Context(), jobRequestKey{}, "comment")
	upload := docs.OwnerLockRunForTest{ID: 1, Context: uploadContext}
	comment := docs.OwnerLockRunForTest{ID: 2, Context: commentContext}
	settlement := docs.OwnerLockRunForTest{ID: 3, Context: uploadContext, SettlementArtifactID: "crafted"}
	unrelated := docs.OwnerLockRunForTest{ID: 4, Context: t.Context(), SettlementArtifactID: "other"}
	untagged := docs.OwnerLockRunForTest{ID: 5}
	hold := func(run docs.OwnerLockRunForTest, start, end int) jobHold {
		return jobHold{run: run, start: at.Add(time.Duration(start) * time.Millisecond), end: at.Add(time.Duration(end) * time.Millisecond)}
	}
	for _, test := range []struct {
		name  string
		holds []jobHold
	}{
		{"one try", []jobHold{hold(upload, 2600, 2950), hold(comment, 2950, 2970), hold(settlement, 5800, 5815)}},
		{"retries and unrelated settlement", []jobHold{hold(upload, 2600, 2700), hold(comment, 2950, 2970),
			hold(upload, 2700, 2950), hold(untagged, 5500, 5510), hold(unrelated, 5600, 5610), hold(settlement, 5800, 5815)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, held := range test.holds {
				var request any
				if held.run.Context != nil {
					request = held.run.Context.Value(jobRequestKey{})
				}
				t.Logf("run=%d request=%v settlement=%q span=%s..%s hold=%s", held.run.ID, request,
					held.run.SettlementArtifactID, held.start.Sub(at), held.end.Sub(at), held.end.Sub(held.start))
			}
			write, other := requestHolds(test.holds, "upload"), requestHolds(test.holds, "comment")
			if got := summed(write); got != 350*time.Millisecond {
				t.Fatalf("upload holds = %s, want its 350 ms even though the comment's HTTP window contains them", got)
			}
			if got := summed(other); got != 20*time.Millisecond {
				t.Fatalf("comment holds = %s, want its own 20 ms, without the upload", got)
			}
			if err := checkMainHold(write, 50*time.Millisecond); err == nil {
				t.Fatal("the upload's 350 ms passed main's 50 ms plus 250 ms")
			}
			room := settlementHolds(test.holds, "crafted")
			if len(room) != 1 || summed(room) != 15*time.Millisecond {
				t.Fatalf("room holds = %+v, want only its own 15 ms settlement", room)
			}
			if err := checkMainHold(room, 50*time.Millisecond); err != nil {
				t.Fatalf("the later settlement is the old false-pass substitute, but should pass by itself: %v", err)
			}
			commentStart, commentEnd := at.Add(2400*time.Millisecond), at.Add(2980*time.Millisecond)
			var oldWrite []jobHold
			for _, hold := range test.holds {
				if hold.start.Before(commentStart) || hold.end.After(commentEnd) {
					oldWrite = append(oldWrite, hold)
				}
			}
			if err := checkMainHold(oldWrite, 50*time.Millisecond); err != nil {
				t.Fatalf("the witness no longer reproduces the old containment false pass: %v", err)
			}
		})
	}
	if err := checkMainHold(nil, 50*time.Millisecond); err == nil {
		t.Fatal("a request with no attributed owner-lock hold passed")
	}
	boundary := []jobHold{hold(upload, 2600, 2900)}
	if err := checkMainHold(boundary, 50*time.Millisecond); err != nil {
		t.Fatalf("exactly main plus 250 ms failed: %v", err)
	}
	boundary[0].end = boundary[0].end.Add(time.Nanosecond)
	if err := checkMainHold(boundary, 50*time.Millisecond); err == nil {
		t.Fatal("main plus 250 ms and one nanosecond passed")
	}
}

func TestMainHoldRejectsUnrepresentableComparisonBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		raw  string
		want bool
	}{
		{"50", true}, {" 0.000001 ", true}, {"9223372036604", true}, {"9223372036604.775", true},
		{"0", false}, {"-1", false}, {"0.0000009", false}, {"1e-300", false},
		{"NaN", false}, {"+Inf", false}, {"-Inf", false}, {"not-a-number", false}, {"", false},
		{"9223372036604.777", false}, {"9223372036605", false}, {"9223372036854", false}, {"9223372036855", false}, {"1e100", false},
	} {
		t.Run(test.raw, func(t *testing.T) {
			hold, ok := parseMainHold(test.raw)
			if ok != test.want {
				t.Fatalf("parseMainHold(%q) = %s, %t, want accepted %t", test.raw, hold, ok, test.want)
			}
			if ok && (hold <= 0 || hold > time.Duration(math.MaxInt64)-250*time.Millisecond) {
				t.Fatalf("accepted hold %s has no positive duration or 250 ms headroom", hold)
			}
		})
	}
	for _, test := range []struct {
		raw  string
		want time.Duration
	}{{"50", 50 * time.Millisecond}, {"0.000001", time.Nanosecond}} {
		if got, ok := parseMainHold(test.raw); !ok || got != test.want {
			t.Errorf("parseMainHold(%q) = %s, %t, want %s, true", test.raw, got, ok, test.want)
		}
	}
}
