package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yuin/goldmark"

	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOutboxMessageCrashRecoveryPostsOnceAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: "The durable message."}, now))

	first := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: crashAfterPostStore{Store: records}, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("first delivery = %v; a failed finish leaves the row leased and is not the tick's error", err)
	}
	if remaining := outboxRows(t, pool); remaining != 1 {
		t.Fatalf("outbox rows after crash = %d, want leased unfinished row", remaining)
	}

	restarted := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now.Add(outboxLease + time.Second) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now.Add(outboxLease + time.Second) },
	}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("restart recovery: %v", err)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows after recovery = %d, want finished row", remaining)
	}

	bodies, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil {
		t.Fatalf("read real Dispatch posts: %v", err)
	}
	markers := 0
	for _, post := range bodies {
		if strings.Contains(post.Body, "<!-- legion-outbox:") {
			markers++
		}
	}
	if markers != 1 {
		t.Fatalf("outbox-marked posts = %d in %#v, want one post across crash recovery", markers, bodies)
	}
}

func TestOutboxPostsALongPacketWholeAndOnceAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	now := time.Now().UTC()
	packet := record.MessagePost{Body: strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 6665)+"\n\n", 6), "\n\n")}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, packet, now))
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the queued row: %v", err)
	}

	first := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: crashAfterPostStore{Store: records}, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("first delivery = %v; a failed finish leaves the row leased and is not the tick's error", err)
	}
	restarted := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now.Add(outboxLease + time.Second) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now.Add(outboxLease + time.Second) },
	}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("restart recovery: %v", err)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows after recovery = %d, want the row posted and finished", remaining)
	}

	bodies, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil {
		t.Fatalf("read real Dispatch posts: %v", err)
	}
	if want := packet.Posted(id); len(bodies) != 1 || bodies[0].Body != want {
		t.Fatalf("Dispatch posts = %d, want the 40,000-character packet posted once, whole, under row %d's marker", len(bodies), id)
	}
	cut, truncated := commentCreatedEvent(t, baseURL, token, issue)
	if !truncated || strings.Contains(cut, record.MessageMarker(id)) {
		t.Fatalf("the comment.created event carries %d characters (truncated=%v), want a cut body with no marker in it", len(cut), truncated)
	}
}

func TestANoticeAStatusReasonAndBothFencesAreCommentsAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	requests := &requestLog{base: dispatch.BearerTransport(token, nil)}
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), requests)
	now := time.Now().UTC()
	run := func(store record.Store) {
		t.Helper()
		runner := &outbox{
			dispatchProject: "LEGION", log: quietLogger(), pool: pool, records: store, dispatch: client,
			now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
			coreNow: func() time.Time { return now },
		}
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	read := func() dispatch.Issue {
		t.Helper()
		shown, err := client.IssueRow(context.Background(), issue)
		if err != nil {
			t.Fatalf("read %s: %v", issue, err)
		}
		return shown
	}

	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: "A notice of the daemon's."}, now))
	notice := newestRowID(t, pool)
	run(crashAfterPostStore{Store: records})
	now = now.Add(outboxLease + time.Second)
	run(records)

	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.OrdinaryStatusWrite("in_progress", read().Status, "The reason of the daemon's write."), now))
	reason := newestRowID(t, pool)
	run(records)

	reading := read()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.ReassertStatusWrite(reading.Status, "testing", reading.LastSeq), now))
	setBack := newestRowID(t, pool)
	run(records)
	fenced := read()
	if fenced.LastSeq != reading.LastSeq+1 {
		t.Fatalf("the set-back's fence moved %s from sequence %d to %d, want one event past its reading", issue, reading.LastSeq, fenced.LastSeq)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows after the runs = %d, want the notice, the status write and the set-back finished", remaining)
	}

	held := record.OwnWriteAsker{Issue: issue, ReadingSeq: fenced.LastSeq, Status: "todo", Requester: claim.RoleController}
	if err := intake.FenceOwnWrite(context.Background(), client, held); err != nil {
		t.Fatalf("fence the unsettled write: %v", err)
	}
	if after := read(); after.LastSeq != fenced.LastSeq+1 {
		t.Fatalf("the unsettled write's fence moved %s from sequence %d to %d, want one event past its reading", issue, fenced.LastSeq, after.LastSeq)
	}

	var posts []postEvent
	for _, event := range postEvents(t, baseURL, token, issue) {
		if event.Type == "comment.created" || event.Type == "message.created" {
			posts = append(posts, event)
		}
	}
	wants := []struct {
		what string
		has  func(body string) bool
	}{
		{"the notice", func(body string) bool { return strings.HasSuffix(body, record.MessageMarker(notice)) }},
		{"the reason", func(body string) bool {
			return strings.HasPrefix(body, "The reason of the daemon's write.") && strings.HasSuffix(body, record.MessageMarker(reason))
		}},
		{"the set-back's fence", func(body string) bool {
			return strings.Contains(body, "may not have landed") && strings.HasSuffix(body, record.MessageMarker(setBack))
		}},
		{"the unsettled write's fence", func(body string) bool { return body == held.Fence() }},
	}
	if len(posts) != len(wants) {
		t.Fatalf("%s holds the posts %+v, want %d", issue, posts, len(wants))
	}
	for i, want := range wants {
		post := posts[i]
		if post.Type != "comment.created" || post.Actor.Kind != "session" || post.Actor.ID != dispatch.DaemonSession(issue) || !want.has(post.Payload.Body) {
			t.Errorf("post %d = %+v, want %s as a comment.created of the daemon's session %s", i, post, want.what, dispatch.DaemonSession(issue))
		}
	}
	comments := http.MethodPost + " /api/v1/issues/" + issue + "/comments"
	if posts := sentPosts(t, requests); !slices.Equal(posts, []string{comments, comments, comments, comments}) {
		t.Errorf("the daemon's client posted %q, want one comment post for each of the four, none after the restart", posts)
	}
}

func TestANoticeThatNamesPartiesReachesNoneAndIsPostedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	before, err := client.IssueRow(context.Background(), issue)
	if err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}
	var wrote, posted strings.Builder
	var rendered []string
	text := func(words string) { wrote.WriteString(words); posted.WriteString(words) }
	party := func(address string, prose bool) {
		wrote.WriteString(address)
		posted.WriteString(strings.Replace(address, "dispatch://", `dispatch\://`, 1))
		if prose {
			rendered = append(rendered, address)
		}
	}
	text("Sent back to ")
	party("dispatch://agent/ses_reviewer", true)
	text(", ")
	party("dispatch://role/legion-legion-legion-1-reviewer", true)
	text(" and ")
	party("dispatch://person/alice@example.com", true)
	text(", as ")
	party("dispatch://agent/legion-daemon:LEGION", true)
	text(" said.\n\nAlso asked")
	for i := range 11 {
		text(" ")
		party(fmt.Sprintf("dispatch://agent/ses_other%d", i+1), true)
	}
	text(".\n\nA stray backtick: `")
	party("dispatch://agent/ses_tick", true)
	text(" ends nothing.\n\nIn code: `see ")
	party("dispatch://agent/ses_code", false)
	text(" now`.\n\n<span title=\"")
	party("dispatch://agent/ses_html", false)
	text("\">tagged</span>\n\n```\n")
	party("dispatch://agent/ses_fence", false)
	text("\n```\n\nSee [the reviewer](")
	party("dispatch://agent/ses_link", false)
	text(")/artifact/x and dispatch://agent/ses_reviewer/artifact/notes-md.\n\nSent back at [the reviewer](")
	party("dispatch://agent/ses_linked", false)
	text(")")
	party("dispatch://agent/legion-daemon:LEGION", true)
	text("'s request, after [the tester](")
	party("dispatch://agent/ses_tester", false)
	text(")")
	party("dispatch://role/legion-legion-legion-1-tester", true)
	text("'s.")
	const moved = "Legion moved this issue from testing back to implementing at the tester's request: "
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: moved + wrote.String()}, now))
	notice := newestRowID(t, pool)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.OrdinaryStatusWrite("in_progress", before.Status, wrote.String()), now))
	reason := newestRowID(t, pool)
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(), pool: pool, records: records, dispatch: client,
		now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		coreNow: func() time.Time { return now },
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows after the run = %d, want the notice and the status write posted and finished, none refused", remaining)
	}
	var threads []struct {
		ID string `json:"id"`
	}
	dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+issue+"/comments", nil, &threads)
	stored := map[string]string{
		moved + posted.String() + "\n\n" + record.MessageMarker(notice): "the notice",
		posted.String() + "\n\n" + record.MessageMarker(reason):         "the reason",
	}
	if len(threads) != len(stored) {
		t.Fatalf("%s holds %d comments, want the notice's and the reason's", issue, len(threads))
	}
	for _, thread := range threads {
		var read struct {
			Comment struct {
				Body       string            `json:"body"`
				Mentions   []json.RawMessage `json:"mentions"`
				Deliveries []json.RawMessage `json:"deliveries"`
			} `json:"comment"`
		}
		dispatchCall(t, baseURL, http.MethodGet, "/api/v1/comments/"+thread.ID, nil, &read)
		what, found := stored[read.Comment.Body]
		if !found {
			t.Errorf("comment %s stores %q, want the notice or the reason with each party address escaped and nothing else changed", thread.ID, read.Comment.Body)
			continue
		}
		if len(read.Comment.Mentions) != 0 || len(read.Comment.Deliveries) != 0 {
			t.Errorf("%s's comment mentions %s and has the delivery attempts %s, want neither", what, read.Comment.Mentions, read.Comment.Deliveries)
		}
		var html bytes.Buffer
		if err := goldmark.Convert([]byte(read.Comment.Body), &html); err != nil {
			t.Fatalf("render %s's comment: %v", what, err)
		}
		for _, address := range rendered {
			if !strings.Contains(html.String(), address) {
				t.Errorf("%s's comment renders without %q as the agent wrote it:\n%s", what, address, html.String())
			}
		}
	}
	for _, event := range postEvents(t, baseURL, token, issue) {
		if event.Type == "comment.delivery" {
			t.Errorf("%s's log holds a comment.delivery event, want no delivery of either comment", issue)
		}
	}
}

func TestAFallbackNoticeCopiesALiveControllerLinkWithoutAMentionIntent(t *testing.T) {
	t.Parallel()
	const session = "ses_controller"
	const link = "[the controller](dispatch://agent/" + session + ")"
	const entry = `{"session_id":"` + session + `","title":"controller","state":"live","capabilities":["aside","btw","steer"]}`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+session:
			_, _ = io.WriteString(w, entry)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = io.WriteString(w, "["+entry+"]")
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = io.WriteString(w, `{"event_id":"controller-mention","recipient":"`+session+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer listener.Close()
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"ENVOY_URL=" + listener.URL}})
	issue := createScratchDispatchIssue(t, scratch.base)
	var control struct {
		Key string `json:"key"`
	}
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "An ordinary controller mention"}, &control)
	var direct struct {
		ID       string `json:"id"`
		Mentions []struct {
			Target    string `json:"target"`
			SessionID string `json:"session_id"`
		} `json:"mentions"`
	}
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v1/issues/"+control.Key+"/comments",
		map[string]string{"body": link, "delivery": "btw"}, &direct)
	if len(direct.Mentions) != 1 || direct.Mentions[0].Target != "session:"+session || direct.Mentions[0].SessionID != session {
		t.Fatalf("the ordinary comment did not resolve the live controller: %+v", direct.Mentions)
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	intents := func(id string) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, "select count(*) from delivery_intents where post_kind = 'comment' and post_id = $1", id).Scan(&n); err != nil {
			t.Fatalf("read the delivery intents for comment %s: %v", id, err)
		}
		return n
	}
	if got := intents(direct.ID); got != 1 {
		t.Fatalf("the ordinary controller mention made %d delivery intents, want one", got)
	}
	const rowID = 42
	copied := link + "\n```\n~~~~\n" + link
	runner := &outbox{
		dispatchProject: "LEGION",
		dispatch:        dispatch.New(scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(scratch.token, nil)),
		log:             quietLogger(),
	}
	if err := runner.noticeOnIssue(ctx, record.OutboxRow{ID: rowID, Issue: issue, CreatedAt: time.Now().UTC()}, noticeJob{
		target:     notice.ControllerTarget,
		escalation: record.Notice{Kind: record.TriageNotice, Reason: copied},
	}); err != nil {
		t.Fatalf("post the fallback through Dispatch: %v", err)
	}
	var threads []struct {
		ID string `json:"id"`
	}
	dispatchCall(t, scratch.base, http.MethodGet, "/api/v1/issues/"+issue+"/comments", nil, &threads)
	if len(threads) != 1 {
		t.Fatalf("the fallback issue holds %d comments, want one", len(threads))
	}
	var stored struct {
		Comment struct {
			Body     string            `json:"body"`
			Mentions []json.RawMessage `json:"mentions"`
		} `json:"comment"`
	}
	dispatchCall(t, scratch.base, http.MethodGet, "/api/v1/comments/"+threads[0].ID, nil, &stored)
	if got := intents(threads[0].ID); got != 0 || len(stored.Comment.Mentions) != 0 {
		t.Fatalf("the copied notice made %d delivery intents and mentions %s, want neither", got, stored.Comment.Mentions)
	}
	const marker = "<!-- legion-outbox:42 -->"
	beforeMarker, hasMarker := strings.CutSuffix(stored.Comment.Body, "\n\n"+marker)
	closingLine := strings.LastIndexByte(beforeMarker, '\n')
	if !hasMarker || closingLine < 0 {
		t.Fatalf("the fallback did not end with row 42's marker on its own: %q", stored.Comment.Body)
	}
	fence := beforeMarker[closingLine+1:]
	if len(fence) < 3 || strings.Trim(fence, "`") != "" {
		t.Fatalf("the fallback has no closing fence before row 42's marker: %q", stored.Comment.Body)
	}
	_, quote, hasOpeningLine := strings.Cut(beforeMarker, "\n"+fence+"\n")
	quote, hasClosingFence := strings.CutSuffix(quote, "\n"+fence)
	if !hasOpeningLine || !hasClosingFence || !strings.Contains(quote, copied) {
		t.Fatalf("the fallback did not store the copied notice inside matching fences before row 42's marker: %q", stored.Comment.Body)
	}

	var longIssue struct {
		Key string `json:"key"`
	}
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "A long fallback notice"}, &longIssue)
	long := link + "\n" + strings.Repeat("`", 20_000) + "\n" + strings.Repeat("𝄞", 20_000)
	if err := runner.noticeOnIssue(ctx, record.OutboxRow{ID: 43, Issue: longIssue.Key, CreatedAt: time.Now().UTC()}, noticeJob{
		target:     notice.ControllerTarget,
		escalation: record.Notice{Kind: record.TriageNotice, Reason: long},
	}); err != nil {
		t.Fatalf("real Dispatch refused the long quoted fallback: %v", err)
	}
	threads = nil
	dispatchCall(t, scratch.base, http.MethodGet, "/api/v1/issues/"+longIssue.Key+"/comments", nil, &threads)
	if len(threads) != 1 || intents(threads[0].ID) != 0 {
		t.Fatalf("the long fallback holds %d comments, want one with no mention intent", len(threads))
	}
}

func TestAFallbackKeepsItsOwnPostWhenAnotherCommentQuotesItsRowMarker(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	now := time.Now().UTC()
	runner := &outbox{
		dispatchProject: "LEGION",
		dispatch:        dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		log:             quietLogger(),
	}
	post := func(t *testing.T, issue string, id int64, reason string) {
		t.Helper()
		if err := runner.noticeOnIssue(t.Context(), record.OutboxRow{ID: id, Issue: issue, CreatedAt: now}, noticeJob{
			target:     notice.ControllerTarget,
			escalation: record.Notice{Kind: record.TriageNotice, Reason: reason},
		}); err != nil {
			t.Fatalf("post fallback for row %d of %s: %v", id, issue, err)
		}
	}
	t.Run("marker inside another fallback", func(t *testing.T) {
		const quoted = "<!-- legion-outbox:72 -->"
		for range 2 {
			post(t, issue, 71, "The first notice quotes:\n"+quoted)
			post(t, issue, 72, "The second notice still needs a post.")
		}
		got := map[string]int{}
		for _, event := range postEvents(t, base, token, issue) {
			if event.Type == "comment.created" && event.Actor.Kind == "session" && event.Actor.ID == "legion-daemon:LEGION" {
				body := strings.TrimSpace(event.Payload.Body)
				footer := body[strings.LastIndexByte(body, '\n')+1:]
				got[footer]++
				if footer == "<!-- legion-outbox:71 -->" && !strings.Contains(body, quoted) {
					t.Fatalf("the first comment does not contain the quoted marker: %q", body)
				}
			}
		}
		if len(got) != 2 || got["<!-- legion-outbox:71 -->"] != 1 || got[quoted] != 1 {
			t.Fatalf("terminal daemon markers = %v, want one fallback comment each for rows 71 and 72", got)
		}
	})
	t.Run("terminal marker in a person's comment", func(t *testing.T) {
		var ownIssue struct {
			Key string `json:"key"`
		}
		dispatchCall(t, base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "A quoted marker from a person"}, &ownIssue)
		const footer = "<!-- legion-outbox:73 -->"
		dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+ownIssue.Key+"/comments",
			map[string]string{"body": "A person posted this.\n\n" + footer}, nil)
		for range 2 {
			post(t, ownIssue.Key, 73, "The controller's notice was not delivered.")
		}
		var human, daemon int
		for _, event := range postEvents(t, base, token, ownIssue.Key) {
			if event.Type != "comment.created" || !strings.HasSuffix(strings.TrimSpace(event.Payload.Body), "\n"+footer) {
				continue
			}
			switch {
			case event.Actor.Kind == "user" && event.Actor.ID == "smoke":
				human++
			case event.Actor.Kind == "session" && event.Actor.ID == "legion-daemon:LEGION":
				daemon++
			}
		}
		if human != 1 || daemon != 1 {
			t.Fatalf("terminal marker was posted %d times by a person and %d by the daemon, want one each", human, daemon)
		}
	})
}

func TestOutboxFinishesAPostDispatchRefusesAndTellsTheArchitectAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	now := time.Now().UTC()
	over := record.MessagePost{Body: "READY #42 at head for " + issue + "\n\n" + strings.Repeat("x", 32001)}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, over, now))
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	bodies, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil {
		t.Fatalf("read real Dispatch posts: %v", err)
	}
	if len(bodies) != 0 {
		t.Fatalf("Dispatch posts = %#v, want the refused post on no issue", bodies)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the refused post finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, issue) || !strings.Contains(notice.Reason, "CAP_EXCEEDED") ||
		!strings.Contains(notice.Reason, "READY #42 at head for "+issue) {
		t.Fatalf("the notice = %+v, want message-refused to the architect naming %s, the message's first line and Dispatch's refusal", notice, issue)
	}
}

func TestOutboxSetsTheStatusOfAWriteWhoseReasonDispatchRefusesAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	before, err := client.IssueRow(context.Background(), issue)
	if err != nil {
		t.Fatalf("read the scratch issue: %v", err)
	}
	now := time.Now().UTC()
	reason := "Closed by its architect before its first phase: " + strings.Repeat("x", 32001)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue,
		record.OrdinaryStatusWrite("done", before.Status, reason), now))
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	bodies, err := client.NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil {
		t.Fatalf("read real Dispatch posts: %v", err)
	}
	if len(bodies) != 0 {
		t.Fatalf("Dispatch posts = %#v, want the refused reason on no issue", bodies)
	}
	after, err := client.IssueRow(context.Background(), issue)
	if err != nil {
		t.Fatalf("read the scratch issue after the run: %v", err)
	}
	if after.Status != "done" {
		t.Fatalf("the issue stands at %q, want done written though its reason was refused", after.Status)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, issue) || !strings.Contains(notice.Reason, "CAP_EXCEEDED") ||
		!strings.Contains(notice.Reason, "The status done was set on the issue all the same") {
		t.Fatalf("the notice = %+v, want message-refused to the architect naming %s, Dispatch's refusal and the status it set", notice, issue)
	}
}

func TestTheDaemonClientNamesItselfToScratchDispatch(t *testing.T) {
	t.Parallel()
	served := &syncBuffer{}
	d := startScratchDispatchOn(t, scratchDispatchOptions{log: served})
	issue := createScratchDispatchIssue(t, d.base)
	if _, err := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, nil)).IssueRow(context.Background(), issue); err != nil {
		t.Fatalf("read %s through the daemon's client: %v", issue, err)
	}

	path := "/api/v2/issues/" + issue
	var line string
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		line = accessLogLine(served.String(), http.MethodGet, path)
		return line != ""
	}) {
		t.Fatalf("Dispatch logged no access line for GET %s:\n%s", path, served.String())
	}
	if got := textLogValue(line, "user_agent"); got != "legion-daemon/(devel)" {
		t.Fatalf("the access line's user_agent = %q, want legion-daemon/(devel):\n%s", got, line)
	}
}

func accessLogLine(output, method, path string) string {
	for line := range strings.Lines(output) {
		if strings.Contains(line, `msg="dispatch: request"`) && textLogValue(line, "method") == method && textLogValue(line, "path") == path {
			return strings.TrimRight(line, "\n")
		}
	}
	return ""
}

func textLogValue(line, key string) string {
	at := strings.Index(line, " "+key+"=")
	if at < 0 {
		return ""
	}
	rest := strings.TrimRight(line[at+len(key)+2:], "\n")
	if strings.HasPrefix(rest, `"`) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return ""
		}
		value, err := strconv.Unquote(quoted)
		if err != nil {
			return ""
		}
		return value
	}
	if end := strings.IndexByte(rest, ' '); end >= 0 {
		return rest[:end]
	}
	return rest
}

func TestRoleHoldersLandInScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	r := newRoleHoldersRig(t)
	r.runner.dispatch = dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	logs := &syncBuffer{}
	r.runner.log = slog.New(slog.NewTextHandler(logs, nil))
	tester := r.seedClaim(issue, claim.RoleTester, "ses-tester", "ready", time.Minute)

	holders := func() []dispatch.RoleHolder {
		t.Helper()
		return scratchRoleHolders(t, baseURL, token, issue)
	}
	run := func() {
		t.Helper()
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		if rows := outboxRows(t, r.pool); rows != 0 {
			t.Fatalf("the outbox holds %d rows after the run, want the publication finished", rows)
		}
	}

	r.enqueue(issue)
	if got := holders(); len(got) != 0 {
		t.Fatalf("before the lane ran, Dispatch lists %+v, want no holder", got)
	}
	run()
	if got, want := holders(), []dispatch.RoleHolder{{Role: "tester", Session: "ses-tester", Claim: string(tester), WorksStep: true}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the publication, Dispatch lists %+v, want %+v", got, want)
	}

	r.moveClaim(tester, "retired")
	r.enqueue(issue)
	run()
	if got := holders(); len(got) != 0 {
		t.Fatalf("after the tester retired, Dispatch lists %+v, want no holder", got)
	}

	r.seedClaim(issue, claim.RoleReviewer, "ses reviewer", "ready", time.Minute)
	r.enqueue(issue)
	run()
	if got := holders(); len(got) != 0 {
		t.Fatalf("after the refused publication, Dispatch lists %+v, want the set it held, no holder", got)
	}
	var refused []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "role-holders publish refused by Dispatch") {
			refused = append(refused, line)
		}
	}
	if len(refused) != 1 || !strings.Contains(refused[0], "level=ERROR") || !strings.Contains(refused[0], "issue="+issue) ||
		!strings.Contains(refused[0], "code=INVALID_ROLE_HOLDER") {
		t.Fatalf("the refusal was logged as %q, want one ERROR line naming %s and INVALID_ROLE_HOLDER", refused, issue)
	}
}

func scratchRoleHolders(t *testing.T, baseURL, token, issue string) []dispatch.RoleHolder {
	t.Helper()
	status, body := dispatchAnswerWith(t, baseURL, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/role-holder-session-set", nil, bearing(token))
	if status != http.StatusOK {
		t.Fatalf("read the role holders of %s = %d %s", issue, status, body)
	}
	var read struct {
		Issue   string                `json:"issue"`
		Holders []dispatch.RoleHolder `json:"holders"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the role holders of %s %s: %v", issue, body, err)
	}
	if read.Issue != issue {
		t.Fatalf("the read answered issue %q, want %s", read.Issue, issue)
	}
	return read.Holders
}

func TestAnEndedClaimRecordsWithNoRoleInScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": "verification.md",
		"content": ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
			"The scratch Dispatch records a result against the check.\n:::\n",
	}, nil)
	r := newRoleHoldersRig(t)
	r.runner.dispatch = dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	tester := r.seedClaim(issue, claim.RoleTester, "ses-tester", "ready", time.Minute)

	publish := func() {
		t.Helper()
		r.enqueue(issue)
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		if rows := outboxRows(t, r.pool); rows != 0 {
			t.Fatalf("the outbox holds %d rows after the run, want the publication finished", rows)
		}
	}
	recordPass := func(when string) (string, string) {
		t.Helper()
		status, answer := dispatchAnswerWith(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": "k1", "verdict": "pass", "commit": "1111111111111111111111111111111111111111",
			"negative_control": "Break it and watch it fail.",
			"actor":            map[string]string{"kind": "session", "id": "ses-tester"},
		}, bearing(token))
		if status != http.StatusCreated {
			t.Fatalf("%s: record a pass as ses-tester = %d: %s", when, status, answer)
		}
		var recorded struct {
			Line   string `json:"line"`
			Result struct {
				Role    string `json:"role"`
				Session string `json:"session"`
			} `json:"result"`
		}
		if err := json.Unmarshal(answer, &recorded); err != nil {
			t.Fatalf("%s: decode the answer %s: %v", when, answer, err)
		}
		if recorded.Result.Session != "ses-tester" {
			t.Fatalf("%s: the pass was recorded as session %q, want ses-tester", when, recorded.Result.Session)
		}
		return recorded.Result.Role, recorded.Line
	}

	publish()
	if role, _ := recordPass("while the claim holds its role"); role != "tester" {
		t.Fatalf("while the tester's ready claim is published, the pass was stored with role %q, want tester", role)
	}
	r.moveClaim(tester, "retired")
	if role, _ := recordPass("after the retirement, before its publication"); role != "tester" {
		t.Fatalf("control: before the retirement was published, the pass was stored with role %q, want tester: Dispatch still holds the set that names ses-tester", role)
	}
	publish()
	role, line := recordPass("after the retirement was published")
	if role != "" || !strings.Contains(line, "recorded with no role of the issue.") {
		t.Fatalf("after the retirement was published, the pass was stored with role %q under the line %q, want no role and a line that says so", role, line)
	}
}

type postEvent struct {
	Type  string `json:"type"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Payload struct {
		Body          string `json:"body"`
		BodyTruncated bool   `json:"body_truncated"`
	} `json:"payload"`
}

func postEvents(t *testing.T, baseURL, token, issue string) []postEvent {
	t.Helper()
	replies, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(replies, http.MethodGet, baseURL+"/api/v1/issues/"+url.PathEscape(issue)+"/events?limit=200", nil)
	if err != nil {
		t.Fatalf("create the events request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		t.Fatalf("GET the issue's events: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET the issue's events = %s", response.Status)
	}
	var events []postEvent
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil {
		t.Fatalf("decode the issue's events: %v", err)
	}
	return events
}

func commentCreatedEvent(t *testing.T, baseURL, token, issue string) (string, bool) {
	t.Helper()
	for _, event := range postEvents(t, baseURL, token, issue) {
		if event.Type == "comment.created" {
			return event.Payload.Body, event.Payload.BodyTruncated
		}
	}
	t.Fatal("the issue has no comment.created event")
	return "", false
}

func markedEvents(t *testing.T, baseURL, token, issue, marker string) []string {
	t.Helper()
	var marked []string
	for _, event := range postEvents(t, baseURL, token, issue) {
		if strings.Contains(event.Payload.Body, marker) {
			marked = append(marked, event.Type)
		}
	}
	return marked
}

type crashAfterPostStore struct{ record.Store }

func (crashAfterPostStore) FinishOutbox(context.Context, pgx.Tx, int64, string) error {
	return errors.New("simulated crash before finish")
}

func startScratchDispatch(t *testing.T) (string, string) {
	t.Helper()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	return d.base, d.token
}

func startScratchDispatchWithNATS(t *testing.T, natsURL string) (string, string) {
	t.Helper()
	if natsURL == "" {
		t.Fatal("startScratchDispatchWithNATS was given no NATS server; use startScratchDispatch for a server with no events")
	}
	d := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	return d.base, d.token
}

type scratchDispatchOptions struct {
	natsURL string
	root    string
	binary  string
	log     io.Writer
	env     []string
	github  string
}

type scratchDispatch struct {
	t            *testing.T
	binary       string
	dir          string
	webDist      string
	database     string
	natsURL      string
	token        string
	home         string
	log          io.Writer
	env          []string
	socket       *os.File
	port         int
	base         string
	command      *exec.Cmd
	exited       chan error
	output       *syncBuffer
	github       string
	proofOrigins []string
}

func newScratchDispatch(t *testing.T, root, binary, database, home string) *scratchDispatch {
	return &scratchDispatch{
		t: t, binary: binary, dir: filepath.Join(root, "packages", "envoy"),
		webDist: filepath.Join(root, "packages", "dispatch", "web", "dist"), database: database,
		token: scratchAgentToken, home: home,
	}
}

func startScratchDispatchOn(t *testing.T, options scratchDispatchOptions) *scratchDispatch {
	t.Helper()
	root := options.root
	if root == "" {
		root = os.Getenv(testbuild.RootEnv)
	}
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	binary, database := options.binary, ""
	if binary == "" {
		binary, database = scratchDispatchClone(t, root)
	} else {
		database = testdb.PlainDatabase(t, "dispatch_scratch_test")
	}
	d := newScratchDispatch(t, root, binary, database, filepath.Join(t.TempDir(), "home"))
	d.natsURL, d.log, d.env, d.github = options.natsURL, options.log, options.env, options.github
	if d.github != "" {
		d.env = append([]string{
			"DISPATCH_GITHUB_API_BASE=" + d.github,
			"DISPATCH_APP_CLIENT_ID=Iv1.scratch",
			"DISPATCH_APP_PEM_B64=" + scratchAppKey(t),
		}, options.env...)
	}
	d.env = append(sharedScratchBroker().dispatchEnv(), d.env...)
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		t.Fatalf("create scratch Dispatch home: %v", err)
	}
	if d.natsURL != "" {
		if _, err := testnatsstream.Provision([]string{d.natsURL}, testnatsstream.Settings{Environment: environLookup(d.env)}); err != nil {
			t.Fatalf("provision scratch Dispatch's bus: %v", err)
		}
	}
	t.Cleanup(func() { d.stop() })
	d.start()
	return d
}

func (d *scratchDispatch) start() {
	t := d.t
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	if testDeadline, ok := t.Deadline(); ok && testDeadline.Add(-10*time.Second).Before(deadline) {
		deadline = testDeadline.Add(-10 * time.Second)
	}
	if d.socket == nil {
		d.socket, d.port = ownPort(t)
		d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	}
	fd := int(d.socket.Fd())
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatalf("let scratch Dispatch's socket listen past its closed connections: %v", err)
	}
	if err := syscall.Listen(fd, syscall.SOMAXCONN); err != nil {
		t.Fatalf("listen on scratch Dispatch's port %d: %v", d.port, err)
	}
	listening := fmt.Sprintf(`msg="dispatch: listening" addr=127.0.0.1:%d`, d.port)
	command := exec.Command(d.binary)
	command.Dir = d.dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISPATCH_") && !strings.HasPrefix(entry, "ENVOY_") && !strings.HasPrefix(entry, "NATS_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	bus := "DISPATCH_NATS_DISABLED=1"
	if d.natsURL != "" {
		bus = "NATS_URLS=" + d.natsURL
	}
	command.Env = append(command.Env,
		"DATABASE_URL="+d.database,
		"DISPATCH_AGENT_TOKEN="+d.token,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		bus,
		"DISPATCH_LISTEN_FD=3",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		fmt.Sprintf("DISPATCH_PORT=%d", d.port),
		"DISPATCH_SERVER_URL="+d.base,
		"DISPATCH_WEB_DIST="+d.webDist,
		"HOME="+d.home,
	)
	command.Env = append(command.Env, d.env...)
	command.ExtraFiles = []*os.File{d.socket}
	output := &syncBuffer{}
	command.Stdout = output
	if d.log != nil {
		command.Stdout = io.MultiWriter(output, d.log)
	}
	command.Stderr = command.Stdout
	err := command.Start()
	if err != nil {
		t.Fatalf("start scratch Dispatch: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	d.command, d.exited, d.output = command, exited, output
	if !testwait.Holds(time.Until(deadline), 50*time.Millisecond, func() bool {
		select {
		case err := <-exited:
			d.command = nil
			t.Fatalf("scratch Dispatch exited before it was ready (%v):\n%s", err, output.String())
		default:
		}
		if !strings.Contains(output.String(), listening) {
			return false
		}
		if response, err := pollClient.Get(d.base + "/api/v1"); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("scratch Dispatch did not become ready:\n%s", output.String())
	}
}

func scratchAppKey(t *testing.T) string {
	t.Helper()
	key, err := scratchAppKeyOnce()
	if err != nil {
		t.Fatalf("make the scratch Dispatch App's key: %v", err)
	}
	return key
}

var scratchAppKeyOnce = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return base64.StdEncoding.EncodeToString(block), nil
})

func ownPort(t *testing.T) (*os.File, int) {
	t.Helper()
	var lost []int
	for range ownPortAttempts {
		probe := ownPortSocket(t, "the probe of scratch Dispatch's port")
		if err := syscall.Bind(int(probe.Fd()), &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
			t.Fatalf("take a loopback port for scratch Dispatch: %v", err)
		}
		name, err := syscall.Getsockname(int(probe.Fd()))
		if err != nil {
			t.Fatalf("read scratch Dispatch's port: %v", err)
		}
		port := name.(*syscall.SockaddrInet4).Port
		if err := probe.Close(); err != nil {
			t.Fatalf("close the probe of scratch Dispatch's port: %v", err)
		}
		owner := ownPortSocket(t, "scratch Dispatch's port")
		err = syscall.Bind(int(owner.Fd()), &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
		if err == nil {
			return owner, port
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("bind scratch Dispatch's socket to port %d: %v", port, err)
		}
		_ = owner.Close()
		lost = append(lost, port)
	}
	t.Fatalf("scratch Dispatch's socket bound none of the %d ports its probes chose, each held by another socket at its bind: %v",
		ownPortAttempts, lost)
	return nil, 0
}

const ownPortAttempts = 32

func ownPortSocket(t *testing.T, what string) *os.File {
	t.Helper()
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("make %s: %v", what, err)
	}
	file := os.NewFile(uintptr(fd), what)
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func (d *scratchDispatch) stop() bool {
	if d.command == nil {
		return true
	}
	command := d.command
	d.command = nil
	clean := true
	_ = command.Process.Signal(os.Interrupt)
	giveUp, cancel := replyContext(d.t)
	defer cancel()
	select {
	case err := <-d.exited:
		if err != nil {
			d.t.Errorf("scratch Dispatch stopped: %v\n%s", err, d.output.String())
			clean = false
		}
	case <-giveUp.Done():
		_ = command.Process.Kill()
		<-d.exited
		end, _ := giveUp.Deadline()
		d.t.Errorf("scratch Dispatch did not exit after SIGINT by %s, its replyContext's end, and was killed:\n%s", end.UTC().Format(time.RFC3339Nano), d.output.String())
		clean = false
	}
	fd := int(d.socket.Fd())
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0); err != nil && !errors.Is(err, syscall.EBADF) {
		d.t.Errorf("keep scratch Dispatch's port %d from being shared: %v", d.port, err)
		clean = false
	}
	if err := syscall.Shutdown(fd, syscall.SHUT_RD); err != nil && !errors.Is(err, syscall.EBADF) {
		d.t.Errorf("stop listening on scratch Dispatch's port %d: %v", d.port, err)
		clean = false
	}
	return clean
}

func (d *scratchDispatch) acceptProofsAt(origin string) {
	d.t.Helper()
	d.proofOrigins = append(d.proofOrigins, origin)
	d.env = append(d.env, "DISPATCH_PROOF_ORIGINS="+strings.Join(d.proofOrigins, ","))
	d.stop()
	d.start()
}

func createScratchDispatchIssue(t *testing.T, baseURL string, labels ...string) string {
	t.Helper()
	replies, cancel := replyContext(t)
	defer cancel()
	request := func(path string, body any) *http.Response {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s: %v", path, err)
		}
		req, err := http.NewRequestWithContext(replies, http.MethodPost, baseURL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatalf("create %s request: %v", path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", "smoke")
		response, err := scratchDispatchClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return response
	}
	project := request("/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"})
	if project.StatusCode != http.StatusCreated {
		project.Body.Close()
		t.Fatalf("create scratch project = %s", project.Status)
	}
	project.Body.Close()
	fields := map[string]any{"project": "LEGION", "title": "Crash-safe outbox message"}
	if len(labels) > 0 {
		fields["labels"] = labels
	}
	issue := request("/api/v1/issues", fields)
	defer issue.Body.Close()
	if issue.StatusCode != http.StatusCreated {
		t.Fatalf("create scratch issue = %s", issue.Status)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(issue.Body).Decode(&created); err != nil {
		t.Fatalf("decode scratch issue: %v", err)
	}
	if created.Key == "" {
		t.Fatal("scratch Dispatch created an issue without a key")
	}
	return created.Key
}
