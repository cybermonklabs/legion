package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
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
	"math"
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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/yuin/goldmark"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOutboxPostsDespiteAQuotedOrForeignRowMarkerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	now := time.Now().UTC()
	const quoted = "<!-- legion-outbox:72 -->"
	const foreign = "<!-- legion-outbox:73 -->"
	dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]string{"body": "A person posted this.\n\n" + foreign}, nil)

	post := func(id int64, body string) {
		t.Helper()
		runner := &outbox{dispatchProject: "LEGION", log: quietLogger(),
			dispatch: dispatch.New(base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))}
		row := record.OutboxRow{ID: id, Issue: issue, CreatedAt: now}
		if err := runner.message(t.Context(), row, record.MessagePost{Body: body}); err != nil {
			t.Fatalf("post fallback for row %d: %v", id, err)
		}
	}
	for range 2 {
		post(71, "The first notice quotes:\n"+quoted)
		post(72, "The quoted notice still needs its own post.")
		post(73, "The notice that a person named still needs its own post.")
	}

	daemonMarkers := map[string]int{}
	personPosts := 0
	for _, event := range postEvents(t, base, token, issue) {
		if event.Type != "comment.created" {
			continue
		}
		body := strings.TrimRight(event.Payload.Body, "\r\n")
		marker := body[strings.LastIndexByte(body, '\n')+1:]
		switch {
		case event.Actor.Kind == "session" && event.Actor.ID == "legion-daemon:LEGION":
			daemonMarkers[marker]++
			if marker == "<!-- legion-outbox:71 -->" && !strings.Contains(body, quoted) {
				t.Fatalf("the first comment lost its quoted marker: %q", body)
			}
		case event.Actor.Kind == "user" && marker == foreign:
			personPosts++
		}
	}
	if personPosts != 1 || len(daemonMarkers) != 3 || daemonMarkers["<!-- legion-outbox:71 -->"] != 1 ||
		daemonMarkers[quoted] != 1 || daemonMarkers[foreign] != 1 {
		t.Fatalf("person posts = %d, daemon markers = %v, want the foreign post and one daemon post for each of rows 71–73",
			personPosts, daemonMarkers)
	}
}

func TestOutboxRequiresProvenDaemonMarkerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{})
	scratch.acceptProofsAt(scratch.base)
	issue := createScratchDispatchIssue(t, scratch.base)
	now := time.Now().UTC()
	const marker = "<!-- legion-outbox:74 -->"
	seed := daemonPostRequest(t, scratch, issue, "comments", "The actor only named the daemon.\n\n"+marker, "")
	unsigned := &http.Client{Transport: dispatch.BearerTransport(scratch.token, nil)}
	response, err := unsigned.Do(seed)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("the unsigned control comment answered %s, want 201", response.Status)
	}

	session := dispatch.DaemonSession(issue)
	requests := provedNoticeRequests(t, session)
	runner := &outbox{
		dispatchProject: "LEGION",
		dispatch:        dispatch.New(scratch.base, api.DaemonAPIVersion(), requests, dispatch.WritesAs(session)),
		log:             quietLogger(),
	}
	row := record.OutboxRow{ID: 74, Issue: issue, CreatedAt: now}
	payload := record.MessagePost{Body: "The daemon posted the workspace notice."}
	for range 2 {
		if err := runner.message(t.Context(), row, payload); err != nil {
			t.Fatal(err)
		}
	}
	if posts := sentPosts(t, requests); len(posts) != 1 {
		t.Fatalf("the proved daemon made %d posts, want one despite the unproved marker", len(posts))
	}
	var proved, unproved int
	for _, event := range postEvents(t, scratch.base, scratch.token, issue) {
		if event.Type != "comment.created" || event.Actor.ID != session ||
			!strings.HasSuffix(strings.TrimRight(event.Payload.Body, "\r\n"), marker) {
			continue
		}
		if event.Actor.Proven {
			proved++
		} else {
			unproved++
		}
	}
	if proved != 1 || unproved != 1 {
		t.Fatalf("the issue stored %d proved and %d unproved markers for %s, want one of each", proved, unproved, session)
	}
}

func TestOutboxPostsDespiteAnEditedCutDaemonMarkerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{})
	scratch.acceptProofsAt(scratch.base)
	body := strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 6665)+"\n\n", 6), "\n\n")
	commentIssue := createScratchDispatchIssue(t, scratch.base)
	var messageIssue struct {
		Key string `json:"key"`
	}
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "LEGION", "title": "A long message with an edited marker"}, &messageIssue)
	issues := map[string]string{"comments": commentIssue, "messages": messageIssue.Key}
	for index, route := range []string{"comments", "messages"} {
		t.Run(route, func(t *testing.T) {
			issue := issues[route]
			row := record.OutboxRow{ID: 75 + int64(index), Issue: issue, CreatedAt: time.Now().UTC()}
			session := dispatch.DaemonSession(issue)
			requests := provedNoticeRequests(t, session)
			seed := daemonPostRequest(t, scratch, issue, route, body, "")
			post, err := (&http.Client{Transport: requests.base}).Do(seed)
			if err != nil {
				t.Fatal(err)
			}
			postBody, err := io.ReadAll(post.Body)
			post.Body.Close()
			if err != nil || post.StatusCode != http.StatusCreated {
				t.Fatalf("post the authenticated long body: %s %s (%v)", post.Status, postBody, err)
			}
			events := postEvents(t, scratch.base, scratch.token, issue)
			index := slices.IndexFunc(events, func(event postEvent) bool {
				return event.Actor.Proven && event.Actor.ID == session && event.Payload.BodyTruncated
			})
			if index < 0 || events[index].Payload.ID == "" {
				t.Fatal("the event feed has no authenticated cut creation")
			}

			marker := record.MessageMarker(row.ID)
			editedBody := body + "\n\n" + marker
			editBody, err := json.Marshal(map[string]any{"body": editedBody, "actor": map[string]string{"kind": "session", "id": session}})
			if err != nil {
				t.Fatal(err)
			}
			edit, err := http.NewRequestWithContext(t.Context(), http.MethodPatch,
				scratch.base+"/api/v1/"+route+"/"+events[index].Payload.ID, bytes.NewReader(editBody))
			if err != nil {
				t.Fatal(err)
			}
			edit.Header.Set("Authorization", "Bearer "+scratch.token)
			edit.Header.Set("Content-Type", "application/json")
			res, err := scratchDispatchClient.Do(edit)
			if err != nil {
				t.Fatal(err)
			}
			editReply, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("append the marker with the unproved edit: %s %s (%v)", res.Status, editReply, err)
			}

			client := dispatch.New(scratch.base, api.DaemonAPIVersion(), requests, dispatch.WritesAs(session))
			bodies, err := client.NoticeBodiesSince(t.Context(), issue, row.CreatedAt)
			if err != nil || len(bodies) != 1 || bodies[0].Body != editedBody {
				t.Fatalf("the cut read must reach the edited body before the retry, got %d bodies (%v)", len(bodies), err)
			}
			runner := &outbox{dispatchProject: "LEGION", dispatch: client, log: quietLogger()}
			for range 2 {
				if err := runner.message(t.Context(), row, record.MessagePost{Body: "This is the real notice."}); err != nil {
					t.Fatal(err)
				}
			}
			if posts := sentPosts(t, requests); len(posts) != 1 {
				t.Fatalf("the proved daemon made %d posts, want one despite the edited cut marker", len(posts))
			}
		})
	}
}

func provedNoticeRequests(t *testing.T, session string) *requestLog {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, "LEGION", true, keyThumbprint(t, key))
	proof := cipherclient.NewDPoPTransport(key, http.DefaultTransport)
	return &requestLog{base: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		request := r.Clone(r.Context())
		request.Header.Set("Authorization", "DPoP "+token)
		return proof.RoundTrip(request)
	})}
}

func TestAnIssueNoticeFallbackFinishesOnADefiniteKeyRefusalAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	payload := record.MessagePost{Body: "Architect of " + issue + ": the workspace was kept.", NoticeFallback: true}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	other := record.MessagePost{Body: "Another comment holds the same key."}
	postAs(t, d, issue, "notice-comments", other.RawPost(math.MaxInt64), messageKey("LEGION", newestRowID(t, pool)))
	requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", nil)}
	logs := &syncBuffer{}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records,
		dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), requests), log: slog.New(slog.NewTextHandler(logs, nil)),
		now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	for range 3 {
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	if got := sentPosts(t, requests); len(got) != 1 || !strings.Contains(logs.String(), "KEY_REUSED") {
		t.Fatalf("fallback posts = %q; log = %s; want one post attempt with the real Dispatch key refusal", got, logs.String())
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox kept %d rows after a definite fallback refusal, want no retry or replacement notice", rows)
	}
}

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
		pool:            pool, records: crashAfterPostStore{Store: records}, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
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
		pool:            pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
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
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{})
	baseURL, token := scratch.base, scratch.token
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

	firstWrites := &dispatchWriteLog{rowID: id}
	firstCrash := &leasedOutboxCrash{crashAfterPostStore: crashAfterPostStore{Store: records}, rowID: id}
	first := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: firstCrash, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", firstWrites)),
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	logStart := scratch.output.Len()
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("first delivery = %v; a failed finish leaves the row leased and is not the tick's error", err)
	}
	waitForFirstDispatchWrites(t, scratch.output, logStart, firstCrash.claimedAt, firstWrites.requests())
	restarted := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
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
	fullCore := strings.Repeat(strings.Repeat("x", 30000)+"\n\n", 34) + "y"
	for index, row := range []struct {
		name, body, escaped string
		artifact            bool
	}{
		{"dense parties and astral text", strings.Repeat("dispatch://role/a ", 1760) + strings.Repeat("😀", 160), strings.Repeat(`dispatch\://role/a `, 1760) + strings.Repeat("😀", 160), false},
		{"generated extra block", strings.TrimSuffix(strings.Repeat("x\n\n", 32767), "\n\n"), strings.TrimSuffix(strings.Repeat("x\n\n", 32767), "\n\n"), true},
		{"open fence", "```\n" + strings.Repeat("dispatch://role/a ", 1700), "```\n" + strings.Repeat(`dispatch\://role/a `, 1700), false},
		{"full canonical base plus refusal", fullCore, fullCore, true},
		{"193 CRLF pairs at the canonical base", "", "", true},
	} {
		for _, kind := range []string{"notice", "status"} {
			var created struct {
				Key string `json:"key"`
			}
			body, escaped := row.body, row.escaped
			dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": fmt.Sprintf("Legacy %d %s", index, kind)}, &created)
			observedStatus, targetStatus := "done", "done"
			if row.name == "193 CRLF pairs at the canonical base" && kind == "status" {
				observedStatus, targetStatus = "todo", "in_progress"
				setDispatchStatus(t, baseURL, created.Key, observedStatus)
			} else {
				setDispatchStatus(t, baseURL, created.Key, "done")
			}
			var raw []byte
			var rowKind record.OutboxKind
			if kind == "notice" {
				payload := map[string]any{"body": body}
				if row.artifact {
					payload["artifact"] = map[string]string{"name": "legacy-full-list", "content": "A full list."}
				}
				raw, _ = json.Marshal(payload)
				rowKind = record.OutboxKindDispatchMessage
			} else {
				raw, _ = json.Marshal(map[string]any{"kind": "ordinary", "status": targetStatus, "observedStatus": observedStatus, "reason": body})
				rowKind = record.OutboxKindDispatchStatus
			}
			var legacyID int64
			createdAt := now.Truncate(time.Microsecond)
			if err := pool.QueryRow(context.Background(), `insert into outbox(issue,kind,payload,attempts,next_at,last_error,created_at) values($1,$2,$3::jsonb,0,$4,'',$4) returning id`, created.Key, string(rowKind), raw, createdAt).Scan(&legacyID); err != nil {
				t.Fatal(err)
			}
			if row.name == "full canonical base plus refusal" {
				marker := "\n\n" + record.MessageMarker(legacyID)
				probe, _ := json.Marshal(map[string]any{"body": fullCore + marker, "actor": map[string]string{"kind": "session", "id": "legion-daemon:LEGION"}})
				body = strings.Repeat("z", (1<<20)-len(probe)-4) + "\n\n" + fullCore
				escaped = body
				canonical, _ := json.Marshal(map[string]any{"body": body + marker, "actor": map[string]string{"kind": "session", "id": "legion-daemon:LEGION"}})
				if len(canonical) != 1<<20 {
					t.Fatalf("%s canonical request = %d bytes, want 1048576", kind, len(canonical))
				}
				if kind == "notice" {
					raw, _ = json.Marshal(map[string]any{"body": body, "artifact": map[string]string{"name": "legacy-full-list", "content": "A full list."}})
				} else {
					raw, _ = json.Marshal(map[string]any{"kind": "ordinary", "status": "done", "observedStatus": "done", "reason": body})
				}
				if _, err := pool.Exec(context.Background(), `update outbox set payload=$1::jsonb where id=$2`, raw, legacyID); err != nil {
					t.Fatal(err)
				}
			}
			if row.name == "193 CRLF pairs at the canonical base" {
				digits := strconv.FormatInt(legacyID, 10)
				body = strings.Repeat(strings.Repeat("x", 8000)+"\r\n"+strings.Repeat("y", 8000)+"\r\n\r\n", 64) + strings.Repeat("z", 24087-len(digits)) + "\r\n"
				escaped = strings.Repeat(strings.Repeat("x", 8000)+"\n"+strings.Repeat("y", 8000)+"\n\n", 64) + strings.Repeat("z", 24087-len(digits)) + "\n"
				marker := "\n\n<!-- legion-outbox:" + digits + " -->"
				canonical, err := json.Marshal(map[string]any{"body": escaped + marker, "actor": map[string]string{"kind": "session", "id": "legion-daemon:LEGION"}})
				if err != nil {
					t.Fatal(err)
				}
				rawRequest, err := json.Marshal(map[string]any{"body": body + marker, "actor": map[string]string{"kind": "session", "id": "legion-daemon:LEGION"}})
				if err != nil {
					t.Fatal(err)
				}
				if strings.Count(body, "\r\n") != 193 || len(body) != 1048473-len(digits) || len(escaped+marker) != 1048305 || len(canonical) != 1048576 || len(rawRequest) != 1048962 {
					t.Fatalf("%s CRLF fixture has %d pairs, %d raw bytes, %d LF post bytes and %d/%d canonical/raw JSON bytes", kind, strings.Count(body, "\r\n"), len(body), len(escaped+marker), len(canonical), len(rawRequest))
				}
				if kind == "notice" {
					raw, _ = json.Marshal(map[string]any{"body": body, "artifact": map[string]string{"name": "legacy-full-list", "content": "A full list."}})
				} else {
					raw, _ = json.Marshal(map[string]any{"kind": "ordinary", "status": targetStatus, "observedStatus": observedStatus, "reason": body})
				}
				if _, err := pool.Exec(context.Background(), `update outbox set payload=$1::jsonb where id=$2`, raw, legacyID); err != nil {
					t.Fatal(err)
				}
			}
			var original string
			if err := pool.QueryRow(context.Background(), "select payload::text from outbox where id=$1", legacyID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			writes := &dispatchWriteLog{rowID: legacyID}
			requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", writes)}
			crash := &leasedOutboxCrash{crashAfterPostStore: crashAfterPostStore{Store: records}, rowID: legacyID}
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: crash, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), requests), log: quietLogger(), now: func() time.Time { return now }, coreNow: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
			var statusBefore dispatch.Issue
			checkCRLFStatus := row.name == "193 CRLF pairs at the canonical base" && kind == "status"
			readStatus := func() dispatch.Issue {
				t.Helper()
				issue, err := runner.dispatch.IssueRow(t.Context(), created.Key)
				if err != nil {
					t.Fatal(err)
				}
				return issue
			}
			checkStatusMoved := func(after dispatch.Issue) {
				t.Helper()
				if after.Status != "in_progress" || after.LastSeq <= statusBefore.LastSeq {
					t.Fatalf("CRLF status moved from %s/%d to %s/%d, want in_progress past its first reading", statusBefore.Status, statusBefore.LastSeq, after.Status, after.LastSeq)
				}
			}
			if checkCRLFStatus {
				statusBefore = readStatus()
				if statusBefore.Status != "todo" {
					t.Fatalf("CRLF status starts at %s, want todo", statusBefore.Status)
				}
			}
			logStart := scratch.output.Len()
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if keys := requests.noticeKeys(); !slices.Equal(keys, []string{messageKey("LEGION", legacyID)}) {
				t.Fatalf("%s/%s sent keys %q, want the original legacy row's key", row.name, kind, keys)
			}
			firstCalls := requests.all()
			waitForFirstDispatchWrites(t, scratch.output, logStart, crash.claimedAt, writes.requests())
			var retained, lastError string
			var retainedAt time.Time
			if err := pool.QueryRow(context.Background(), "select payload::text,created_at,last_error from outbox where id=$1", legacyID).Scan(&retained, &retainedAt, &lastError); err != nil {
				t.Fatal(err)
			}
			if retained != original || !retainedAt.Equal(createdAt) {
				t.Fatal("the first attempt changed the legacy row's identity or raw intent")
			}
			statusDeferred, wantPatches := false, 1
			statusPatch := http.MethodPatch + " /api/v2/issues/" + created.Key
			if row.name == "193 CRLF pairs at the canonical base" {
				var payload struct {
					Body   string `json:"body"`
					Reason string `json:"reason"`
				}
				if err := json.Unmarshal([]byte(retained), &payload); err != nil {
					t.Fatal(err)
				}
				retainedBody := payload.Body
				if kind == "status" {
					retainedBody = payload.Reason
					statusAfter := readStatus()
					statusDeferred = !slices.Contains(firstCalls, statusPatch)
					if !statusDeferred && statusAfter.Status == statusBefore.Status &&
						strings.Contains(lastError, "set Dispatch issue "+created.Key+" to in_progress") &&
						strings.Contains(lastError, "context deadline exceeded") {
						statusDeferred, wantPatches = true, 2
					} else if !statusDeferred {
						checkStatusMoved(statusAfter)
					} else if statusAfter.Status != statusBefore.Status ||
						!strings.Contains(lastError, "context deadline exceeded") ||
						(!strings.Contains(lastError, "post Dispatch comment for "+created.Key) &&
							!strings.Contains(lastError, "read Dispatch issue "+created.Key+" after posting the reason of its status write")) {
						t.Fatalf("first CRLF reason sent no status PATCH: status is %s, row error %q, want %s and a timeout posting the reason or reading the issue afterward",
							statusAfter.Status, lastError, statusBefore.Status)
					}
				}
				if retainedBody != body || strings.Count(retainedBody, "\r\n") != 193 {
					t.Fatal("the first attempt did not preserve all 193 CRLF pairs in the raw payload")
				}
			}
			runner.records = records
			runner.now = func() time.Time { return now.Add(outboxLease + time.Second) }
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if keys := requests.noticeKeys(); !slices.Equal(keys, []string{messageKey("LEGION", legacyID)}) {
				t.Fatalf("%s/%s recovery sent keys %q, want only the original attempt under its row's key", row.name, kind, keys)
			}
			if checkCRLFStatus {
				if statusDeferred {
					checkStatusMoved(readStatus())
				}
				var patches int
				for _, request := range requests.all() {
					if request == statusPatch {
						patches++
					}
				}
				if patches != wantPatches {
					t.Fatalf("CRLF status sent %d PATCH requests, want %d across delivery and recovery", patches, wantPatches)
				}
			}
			var comments []struct {
				ID   string `json:"id"`
				Body string `json:"body"`
			}
			dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+created.Key+"/comments", nil, &comments)
			want := escaped
			if row.artifact && kind == "notice" {
				want += "\n\nDispatch refused the full list that this comment links, with status 409 and code ISSUE_CLOSED."
			}
			want += "\n\n" + record.MessageMarker(legacyID)
			if len(comments) != 1 || comments[0].Body != want {
				t.Fatalf("%s/%s did not store the complete independent source once", row.name, kind)
			}
			if row.name == "generated extra block" {
				rawBlocks := strings.Count(body+"\n\n"+record.MessageMarker(legacyID), "\n\n") + 1
				finalBlocks := strings.Count(comments[0].Body, "\n\n") + 1
				wantBlocks := 32768
				if kind == "notice" {
					wantBlocks++
				}
				if rawBlocks != 32768 || finalBlocks != wantBlocks {
					t.Fatalf("%s block counts raw=%d final=%d, want 32768/%d", kind, rawBlocks, finalBlocks, wantBlocks)
				}
			}
			if remaining := outboxRows(t, pool); remaining != 0 {
				t.Fatalf("%s/%s left %d rows", row.name, kind, remaining)
			}
		}
	}
}

type leasedOutboxCrash struct {
	crashAfterPostStore
	rowID     int64
	claimedAt time.Time
}

func (s *leasedOutboxCrash) ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, lease time.Duration) (record.OutboxRow, bool, error) {
	asked := time.Now()
	row, claimed, err := s.crashAfterPostStore.ClaimRow(ctx, tx, id, now, lease)
	if err == nil && claimed && id == s.rowID {
		s.claimedAt = asked
	}
	return row, claimed, err
}

type dispatchWrite struct {
	method, path, userAgent string
}

type dispatchWriteLog struct {
	rowID int64
	mu    sync.Mutex
	sent  []dispatchWrite
}

func (l *dispatchWriteLog) RoundTrip(req *http.Request) (*http.Response, error) {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return http.DefaultTransport.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	l.mu.Lock()
	agent := fmt.Sprintf("legion-outbox-test/%d/%d", l.rowID, len(l.sent)+1)
	req.Header.Set("User-Agent", agent)
	l.sent = append(l.sent, dispatchWrite{req.Method, req.URL.EscapedPath(), agent})
	l.mu.Unlock()
	return http.DefaultTransport.RoundTrip(req)
}

func (l *dispatchWriteLog) requests() []dispatchWrite {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sent)
}

func waitForFirstDispatchWrites(t *testing.T, served *syncBuffer, logStart int, claimedAt time.Time, requests []dispatchWrite) {
	t.Helper()
	if claimedAt.IsZero() {
		t.Fatal("the first outbox delivery did not acquire its row")
	}
	if len(requests) == 0 {
		t.Fatal("the first outbox delivery sent no Dispatch writes")
	}
	deadline := claimedAt.Add(outboxLease)
	waitStarted := time.Now()
	var pending []dispatchWrite
	var observed []string
	ended := func() bool {
		pending = slices.Clone(requests)
		observed = observed[:0]
		for _, line := range dispatchlog.ServerLines(served.String()[logStart:]) {
			if line.Message != "dispatch: request" {
				continue
			}
			method, _ := line.Field("method")
			if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				continue
			}
			path, _ := line.Field("path")
			agent, _ := line.Field("user_agent")
			status, _ := line.Field("status")
			elapsed, _ := line.Field("elapsed_ms")
			stamp, _ := line.Field("time")
			observed = append(observed, fmt.Sprintf("%s %s agent=%s status=%s elapsed_ms=%s at %s", method, path, agent, status, elapsed, stamp))
			request := dispatchWrite{method, path, agent}
			index := slices.Index(pending, request)
			if index < 0 {
				continue
			}
			loggedAt, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatalf("Dispatch logged an invalid completion time for %q: %v\n%s", request, err, line.Raw)
			}
			if loggedAt.Before(claimedAt) || !loggedAt.Before(deadline) {
				t.Fatalf("Dispatch logged %q at %s outside its row lease [%s, %s)\n%s",
					request, stamp, claimedAt.UTC().Format(time.RFC3339Nano), deadline.UTC().Format(time.RFC3339Nano), line.Raw)
			}
			pending = slices.Delete(pending, index, index+1)
		}
		return len(pending) == 0
	}
	waitDeadline := waitStarted.Add(testwait.Bounded(t, deadline.Sub(waitStarted), testwait.Margin()))
	for !ended() {
		left := time.Until(waitDeadline)
		if left <= 0 {
			t.Fatalf("waited %s from the row's acquisition for Dispatch to end %q by the original %s lease at %s; acquired at %s; polling cutoff was %s; still waiting for %q; Dispatch logged %q",
				time.Since(claimedAt), requests, outboxLease, deadline.UTC().Format(time.RFC3339Nano), claimedAt.UTC().Format(time.RFC3339Nano), waitDeadline.UTC().Format(time.RFC3339Nano), pending, observed)
		}
		<-time.After(min(testwait.Poll, left))
	}
	t.Logf("Dispatch ended first-delivery writes %q after waiting %s: %q", requests, time.Since(waitStarted), observed)
}

func TestANoticeAStatusReasonAndAFenceAreCommentsAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", nil)}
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

	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows after the runs = %d, want the notice and the status write finished", remaining)
	}

	reading := read()
	held := record.OwnWriteAsker{Issue: issue, ReadingSeq: reading.LastSeq, Status: "todo", Requester: claim.RoleController}
	if err := intake.FenceOwnWrite(context.Background(), client, held); err != nil {
		t.Fatalf("fence the unsettled write: %v", err)
	}
	if after := read(); after.LastSeq != reading.LastSeq+1 {
		t.Fatalf("the unsettled write's fence moved %s from sequence %d to %d, want one event past its reading", issue, reading.LastSeq, after.LastSeq)
	}
	if _, err := client.SetStatusAtKeyed(context.Background(), reading, "todo", "stale-after-intake-fence"); err == nil {
		t.Fatal("the status read before the fixed intake fence still wrote after it")
	} else {
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" {
			t.Fatalf("stale intake-fence write = %v, want ISSUE_CHANGED", err)
		}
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
	noticeRoute := http.MethodPost + " /api/v2/issues/" + issue + "/notice-comments"
	comments := http.MethodPost + " /api/v2/issues/" + issue + "/comments"
	if posts := sentPosts(t, requests); !slices.Equal(posts, []string{noticeRoute, noticeRoute, comments}) {
		t.Errorf("the daemon's client posted %q, want queued notice routes and the ordinary fixed intake fence", posts)
	}
	if keys := requests.noticeKeys(); !slices.Equal(keys, []string{messageKey("LEGION", notice), messageKey("LEGION", reason)}) {
		t.Errorf("the daemon's row-based keys = %q, want the notice and reason keys in order", keys)
	}
	if keys := requests.commentKeys(); !slices.Equal(keys, []string{""}) {
		t.Errorf("the fixed intake fence's keys = %q, want one request with no Idempotency-Key", keys)
	}
}

func TestANoticeThatNamesPartiesReachesNoneAndIsPostedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/ses_notice_control":
			_, _ = w.Write([]byte(`{"session_id":"ses_notice_control","title":"Notice control","capabilities":["btw","steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"ses_notice_control","title":"Notice control","capabilities":["btw","steer"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"notice-control-envelope","recipient":"ses_notice_control"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte("scratch-notice-dispatch-account"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"ENVOY_URL=" + listener.URL, "ENVOY_ACCOUNT_TOKEN_FILE=" + accountFile}})
	baseURL, token := scratch.base, scratch.token
	database, err := pgxpool.New(context.Background(), scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "envoy", "internal", "dispatch", "text", "testdata", "cases", "body-parties.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture []struct {
		Name    string `json:"name"`
		Body    string `json:"body"`
		Escaped string `json:"escaped"`
		Parties []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"parties"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture) == 0 {
		t.Fatal("the body-party fixture is empty")
	}
	people := map[string]struct{}{"alice@example.com": {}}
	for _, row := range fixture {
		for _, party := range row.Parties {
			if party.Kind == "person" {
				people[party.ID] = struct{}{}
			}
		}
	}
	logins := make([]string, 0, len(people))
	for login := range people {
		logins = append(logins, login)
		if _, err := database.Exec(context.Background(), "insert into public.people(email) values($1) on conflict(email) do nothing", login); err != nil {
			t.Fatal(err)
		}
	}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	var control struct {
		Key string `json:"key"`
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "Independent notice audience controls"}, &control)
	var personControl struct {
		ID string `json:"id"`
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+control.Key+"/comments", map[string]string{"body": "Ask [@O'Connor](dispatch://person/o'connor@example.co.uk)now."}, &personControl)
	var named, enrolled bool
	if err := database.QueryRow(context.Background(), `select exists(select from item_person_mentions where comment_id=$1 and login=$2),exists(select from user_threads where thread_id=$1 and login=$2)`, personControl.ID, "o'connor@example.co.uk").Scan(&named, &enrolled); err != nil {
		t.Fatal(err)
	}
	if !named || !enrolled {
		t.Fatalf("independent apostrophe control: mention=%t inbox=%t, want both", named, enrolled)
	}
	var sessionControl struct {
		ID string `json:"id"`
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+control.Key+"/comments", map[string]string{"body": "Ask dispatch://agent/ses_notice_control."}, &sessionControl)
	var attempts int
	if err := database.QueryRow(context.Background(), "select count(*) from comment_deliveries where comment_id=$1 and target='session:ses_notice_control'", sessionControl.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("independent routed-session control: %d attempts, want one", attempts)
	}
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
	text(" Ask [@O'Connor](")
	party("dispatch://person/o'connor@example.co.uk", false)
	text(")now.")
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
		var personRows int
		if err := database.QueryRow(context.Background(), `select (select count(*) from item_person_mentions where comment_id=$1)+(select count(*) from user_threads where thread_id=$1 and login=any($2))`, thread.ID, logins).Scan(&personRows); err != nil {
			t.Fatal(err)
		}
		if personRows != 0 {
			t.Errorf("%s enrolled a person in Inbox", what)
		}
	}
	type fixtureNotice struct {
		name, issue, escaped string
		row                  int64
	}
	queued := make([]fixtureNotice, 0, len(fixture))
	for _, row := range fixture {
		var created struct {
			Key string `json:"key"`
		}
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": row.Name}, &created)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, created.Key, record.MessagePost{Body: row.Body}, now))
		queued = append(queued, fixtureNotice{name: row.Name, issue: created.Key, escaped: row.Escaped, row: newestRowID(t, pool)})
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("fixture leaves %d unfinished rows", remaining)
	}
	for _, row := range queued {
		dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+row.issue+"/comments", nil, &threads)
		if len(threads) != 1 {
			t.Errorf("%s's issue %s holds %d comments, want exactly one", row.name, row.issue, len(threads))
		}
		found := 0
		suffix := "\n\n" + record.MessageMarker(row.row)
		for _, thread := range threads {
			var read struct {
				Comment struct {
					Body       string            `json:"body"`
					Mentions   []json.RawMessage `json:"mentions"`
					Deliveries []json.RawMessage `json:"deliveries"`
				} `json:"comment"`
			}
			dispatchCall(t, baseURL, http.MethodGet, "/api/v1/comments/"+thread.ID, nil, &read)
			if !strings.HasSuffix(read.Comment.Body, suffix) {
				continue
			}
			found++
			if got := strings.TrimSuffix(read.Comment.Body, suffix); got != row.escaped {
				t.Errorf("%s stored %q, want %q", row.name, got, row.escaped)
			}
			if len(read.Comment.Mentions) != 0 || len(read.Comment.Deliveries) != 0 {
				t.Errorf("%s reached an agent", row.name)
			}
			var recipients int
			if err := database.QueryRow(context.Background(), `select (select count(*) from item_person_mentions where comment_id=$1)+(select count(*) from user_threads where thread_id=$1 and login=any($2))`, thread.ID, logins).Scan(&recipients); err != nil {
				t.Fatal(err)
			}
			if recipients != 0 {
				t.Errorf("%s enrolled a person in Inbox", row.name)
			}
		}
		if found != 1 {
			t.Errorf("%s has %d stored comments, want exactly one under row %d", row.name, found, row.row)
		}
		created := 0
		for _, event := range postEvents(t, baseURL, token, row.issue) {
			if event.Type == "comment.created" {
				created++
			}
			if event.Type == "comment.delivery" {
				t.Errorf("%s's issue %s holds a comment.delivery event, want no delivery", row.name, row.issue)
			}
		}
		if created != 1 {
			t.Errorf("%s's issue %s holds %d comment.created events, want exactly one", row.name, row.issue, created)
		}
	}
	for _, event := range postEvents(t, baseURL, token, issue) {
		if event.Type == "comment.delivery" {
			t.Errorf("%s's log holds a comment.delivery event, want no delivery of either comment", issue)
		}
	}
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
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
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
		pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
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
	var line dispatchlog.Line
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		var found bool
		line, found = accessLogLine(served.String(), http.MethodGet, path)
		return found
	}) {
		t.Fatalf("Dispatch logged no access line for GET %s:\n%s", path, served.String())
	}
	if err := checkScratchDispatchUserAgent(line); err != nil {
		t.Fatal(err)
	}
}

func accessLogLine(output, method, path string) (dispatchlog.Line, bool) {
	for _, line := range dispatchlog.ServerLines(output) {
		gotMethod, _ := line.Field("method")
		gotPath, _ := line.Field("path")
		if line.Message == "dispatch: request" && gotMethod == method && gotPath == path {
			return line, true
		}
	}
	return dispatchlog.Line{}, false
}

func checkScratchDispatchUserAgent(line dispatchlog.Line) error {
	if got, _ := line.Field("user_agent"); got != "legion-daemon/(devel)" {
		return fmt.Errorf("the access line's user_agent = %q, want legion-daemon/(devel):\n%s", got, line.Raw)
	}
	return nil
}

func scratchDispatchListening(output, addr string) bool {
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		if got, _ := line.Field("addr"); line.Message == "dispatch: listening" && got == addr {
			return true
		}
	}
	return false
}

func scratchDispatchReady(output, addr, base string) bool {
	if !scratchDispatchListening(output, addr) {
		return false
	}
	if response, err := pollClient.Get(base + "/api/v1"); err == nil {
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}
	return false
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

	r.moveClaim(tester, "failed")
	r.enqueue(issue)
	run()
	if got := holders(); len(got) != 0 {
		t.Fatalf("after the tester failed, Dispatch lists %+v, want no holder", got)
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
	r.moveClaim(tester, "failed")
	if role, _ := recordPass("after the failure, before its publication"); role != "tester" {
		t.Fatalf("control: before the failure was published, the pass was stored with role %q, want tester: Dispatch still holds the set that names ses-tester", role)
	}
	publish()
	role, line := recordPass("after the failure was published")
	if role != "" || !strings.Contains(line, "recorded with no role of the issue.") {
		t.Fatalf("after the failure was published, the pass was stored with role %q under the line %q, want no role and a line that says so", role, line)
	}
}

type postEvent struct {
	Type  string `json:"type"`
	Actor struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	Payload struct {
		ID            string `json:"id"`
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

// createsStaged starts a scratch Dispatch that creates what its block schema reads and leaves to the
// next release, such as a plan task's role.
var createsStaged = []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}

type scratchDispatchOptions struct {
	natsURL      string
	natsSetupURL string
	root         string
	binary       string
	database     string
	log          io.Writer
	env          []string
	github       string
	addressed    func(base string) []string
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
	binary, database := options.binary, options.database
	switch {
	case binary == "" && database != "":
		t.Fatal("a prepared scratch Dispatch database requires the executable that migrated it")
	case binary == "":
		binary, database = scratchDispatchClone(t, root)
	case database == "":
		database = testdb.PlainDatabase(t, "dispatch_scratch_test")
	}
	d := newScratchDispatch(t, root, binary, database, filepath.Join(t.TempDir(), "home"))
	t.Cleanup(func() {
		if t.Failed() && d.output != nil {
			t.Logf("scratch Dispatch's last warnings and errors:\n%s", lastScratchDispatchFaults(d.output.String()))
		}
	})
	d.natsURL, d.log, d.env, d.github = options.natsURL, options.log, options.env, options.github
	if d.github != "" {
		d.env = append([]string{
			"DISPATCH_GITHUB_API_BASE=" + d.github,
			"DISPATCH_APP_CLIENT_ID=Iv1.scratch",
			"DISPATCH_APP_PEM_B64=" + scratchAppKey(t),
		}, options.env...)
	}
	if options.binary == "" {
		d.env = append([]string{tokenCheckGiveUp(t)}, d.env...)
	}
	d.env = append(sharedScratchBroker().dispatchEnv(), d.env...)
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		t.Fatalf("create scratch Dispatch home: %v", err)
	}
	if options.addressed != nil {
		d.socket, d.port = ownPort(t)
		d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
		d.env = append(d.env, options.addressed(d.base)...)
	}
	if d.natsURL != "" {
		settings := testnatsstream.Settings{Environment: environLookup(d.env)}
		if _, bounded := t.Deadline(); bounded {
			settings.GiveUp, _ = testwait.Context(t).Deadline()
		}
		if _, err := testnatsstream.Provision([]string{d.natsURL}, settings); err != nil {
			t.Fatalf("provision scratch Dispatch's bus: %v", err)
		}
		readRateLaneAt(t, cmp.Or(options.natsSetupURL, d.natsURL))
	}
	t.Cleanup(func() { d.stop() })
	d.start()
	return d
}

func lastScratchDispatchFaults(output string) string {
	const most = 20
	var faults []string
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		if line.Level == "WARNING" || line.Level == "ERROR" {
			faults = append(faults, line.Raw)
		}
	}
	return strings.Join(faults[max(0, len(faults)-most):], "\n")
}

func tokenCheckGiveUp(t *testing.T) string {
	t.Helper()
	deadline, bounded := t.Deadline()
	return "DISPATCH_TEST_BROKER_TOKEN_GIVE_UP=" + clock.DeadlineAt(deadline.Add(-testwait.Margin()), bounded).String()
}

func readRateLaneAt(t *testing.T, natsURL string) {
	t.Helper()
	conn, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatalf("connect to scratch Dispatch's bus: %v", err)
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open scratch Dispatch's JetStream: %v", err)
	}
	readRateLane(t, js)
}

func (d *scratchDispatch) start() {
	t := d.t
	t.Helper()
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
	listening := fmt.Sprintf("127.0.0.1:%d", d.port)
	command := d.subcommand()
	command.Env = append(command.Env, "DISPATCH_LISTEN_FD=3")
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
	if !testwait.Holds(testwait.Remaining(t), 50*time.Millisecond, func() bool {
		select {
		case err := <-exited:
			d.command = nil
			t.Fatalf("scratch Dispatch exited before it was ready (%v):\n%s", err, output.String())
		default:
		}
		return scratchDispatchReady(output.String(), listening, d.base)
	}) {
		t.Fatalf("scratch Dispatch did not become ready:\n%s", output.String())
	}
}

func (d *scratchDispatch) subcommand(arguments ...string) *exec.Cmd {
	command := exec.Command(d.binary, arguments...)
	command.Dir = d.dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISPATCH_") && !strings.HasPrefix(entry, "ENVOY_") && !strings.HasPrefix(entry, "NATS_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	bus := []string{"DISPATCH_NATS_DISABLED=1"}
	if d.natsURL != "" {
		bus = []string{"NATS_URLS=" + d.natsURL, "ENVOY_MACHINE_ID=dispatch-local"}
	}
	command.Env = append(command.Env,
		"DATABASE_URL="+d.database,
		"DISPATCH_AGENT_TOKEN="+d.token,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
	)
	command.Env = append(command.Env, bus...)
	command.Env = append(command.Env,
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		fmt.Sprintf("DISPATCH_PORT=%d", d.port),
		"DISPATCH_SERVER_URL="+d.base,
		"DISPATCH_WEB_DIST="+d.webDist,
		"HOME="+d.home,
	)
	command.Env = append(command.Env, d.env...)
	return command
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
	project := request("/api/v2/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"})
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
