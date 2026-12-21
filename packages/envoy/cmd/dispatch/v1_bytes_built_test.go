package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// v1BytesHeaders are the headers that carry an answer, which
// TestTheSharedV1ReadsAnswerTheBaseBytes compares between the two builds: the media type
// and the encoding, the tag and what a cache may do with it, what the answer varies on, the
// successor Link, Deprecation and Sunset every /api/v1 answer carries, and the cut an as_of read
// answers at with the members it leaves out.
var v1BytesHeaders = []string{
	"Content-Type", "Content-Encoding", "ETag", "Cache-Control", "Vary", "Link", "Deprecation", "Sunset",
	"Dispatch-As-Of", "Dispatch-As-Of-Absent",
}

// v1BytesRead is one read sent to both builds: what it reads, its path and query, and the headers it
// sends beside the caller's.
type v1BytesRead struct {
	name   string
	path   string
	header http.Header
}

// v1BytesAnswer is what one build answered a read: its status, its headers, and its body, decoded
// where it came in gzip.
type v1BytesAnswer struct {
	status int
	header http.Header
	body   []byte
}

// readV1Bytes sends read to p as login on client, asking for identity unless read names an
// Accept-Encoding of its own, and answers what p answered.
func readV1Bytes(t *testing.T, client *http.Client, p *dispatchProcess, login string, read v1BytesRead) v1BytesAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url(read.path), nil)
	if err != nil {
		t.Fatalf("%s: %v", read.name, err)
	}
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set("Accept-Encoding", "identity")
	for name, values := range read.header {
		request.Header[name] = values
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s: GET %s as %s: %v", read.name, read.path, login, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: GET %s as %s: read the body: %v", read.name, read.path, login, err)
	}
	answer := v1BytesAnswer{status: response.StatusCode, header: response.Header, body: body}
	if response.Header.Get("Content-Encoding") != "gzip" {
		return answer
	}
	decoder, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%s: GET %s as %s: decode gzip: %v", read.name, read.path, login, err)
	}
	if answer.body, err = io.ReadAll(decoder); err != nil {
		t.Fatalf("%s: GET %s as %s: decode gzip: %v", read.name, read.path, login, err)
	}
	return answer
}

// v1BytesDifference says how head's answer differs from base's: by status, by one of
// v1BytesHeaders, or at the first byte where the bodies differ, with the bytes around it in each;
// "" where the two are the same.
func v1BytesDifference(head, base v1BytesAnswer) string {
	if head.status != base.status {
		return fmt.Sprintf("the head answered %d %.200q and the base %d %.200q", head.status, head.body, base.status, base.body)
	}
	for _, name := range v1BytesHeaders {
		if inHead, inBase := strings.Join(head.header.Values(name), ", "), strings.Join(base.header.Values(name), ", "); inHead != inBase {
			return fmt.Sprintf("%s: the head sent %q and the base %q", name, inHead, inBase)
		}
	}
	if bytes.Equal(head.body, base.body) {
		return ""
	}
	at := 0
	for at < min(len(head.body), len(base.body)) && head.body[at] == base.body[at] {
		at++
	}
	clip := func(body []byte) string { return strconv.Quote(string(body[max(at-60, 0):min(at+60, len(body))])) }
	return fmt.Sprintf("the %d bodies first differ at byte %d of the head's %d and the base's %d: head %s, base %s",
		head.status, at, len(head.body), len(base.body), clip(head.body), clip(base.body))
}

// TestTheSharedV1ReadsAnswerTheBaseBytes is R3 beyond the issue list: on one seeded
// database (issuelistseed.AccessTree, with the asks the head writes on it) a process of this tree's
// envoy-dispatch, which boots first, and one of the envoy-dispatch built at the base commit that
// DISPATCH_BASE_SERVER names, booted second, answer each read below with the same status, the same
// headers that carry the answer (v1BytesHeaders) and the same body bytes, gzip answers compared once
// decoded, for the corpus's owner, who may read its private project, and for its outsider, who may
// not. The reads: both waiting counts, the private
// project's among them, which an ask handed to the outsider makes 1 for him; the references read,
// with since= and without; the event log, at the present and at a cut; and the issue read of a
// public issue with explicit components, of one that inherits them and of an issue of the private
// project, each at the present, at a cut after the seed and at v1CompareCut. And the writers every
// route passes through, on GET /api/v1/inbox, a buffered read that tags its answer at /api/v1: in
// identity and in gzip, with If-None-Match naming the tag the head answered first, and at a cut,
// each with the successor Link and Deprecation. It fails naming each read, caller and difference.
//
// It skips, naming the build of the base, where DISPATCH_BASE_SERVER is unset, as CI leaves it.
//
// Base verdict: with the base build as both servers, every read is identical. A head whose /api/v1
// project count refuses a project its caller may not see fails it, naming the outsider's read of
// the private project's count.
func TestTheSharedV1ReadsAnswerTheBaseBytes(t *testing.T) {
	t.Parallel()
	baseServer := os.Getenv(v1CompareBaseServerEnv)
	if baseServer == "" {
		t.Skip(v1CompareBaseServerEnv + " is unset: it must name an envoy-dispatch built at the base commit, as " +
			`b=$(mktemp -d) && git archive <base commit> packages/envoy | tar -x -C "$b" && go -C "$b/packages/envoy" build -o "$b/envoy-dispatch" ./cmd/dispatch ` +
			"builds one; CI never sets it")
	}
	// The two builds serve at once.
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	var seededThrough int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&seededThrough); err != nil {
		t.Fatalf("read the seed's last event: %v", err)
	}
	open := func(project string, count int) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select key from issues where project_key = $1 and closed_at is null order by key limit $2`, project, count)
		if err != nil {
			t.Fatalf("read the open issues of %s: %v", project, err)
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatalf("read an open issue of %s: %v", project, err)
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil || len(keys) < count {
			t.Fatalf("UNKNOWN: %s holds %d open issues (%v), want %d", project, len(keys), err, count)
		}
		return keys
	}
	historic, err := time.Parse(time.RFC3339, v1CompareCut)
	if err != nil {
		t.Fatalf("parse %s: %v", v1CompareCut, err)
	}
	pick := func(what, statement string, project string) string {
		t.Helper()
		var key string
		if err := database.Pool.QueryRow(ctx, statement, project, historic).Scan(&key); err != nil {
			t.Fatalf("UNKNOWN: read %s made before %s: %v", what, v1CompareCut, err)
		}
		return key
	}
	publicOpen := open(corpus.PublicProject, 4)
	privateOpen := open(corpus.PrivateProject, 1)[0]
	explicit := pick("an issue of the public project with explicit components", `
		select i.key from issues i join issue_components c on c.issue_key = i.key
		where i.project_key = $1 and c.mode = 'explicit' and i.created_at < $2
		order by i.key limit 1`, corpus.PublicProject)
	inherited := pick("an issue of the public project that inherits its parent's explicit components", `
		select i.key from issues i
		join issues p on p.key = i.parent_key and p.project_key = i.project_key
		join issue_components c on c.issue_key = p.key and c.mode = 'explicit'
		where i.project_key = $1 and i.created_at < $2
		  and not exists (select 1 from issue_components own where own.issue_key = i.key)
		order by i.key limit 1`, corpus.PublicProject)
	private := pick("an issue of the private project", `
		select key from issues where project_key = $1 and created_at < $2 order by key limit 1`, corpus.PrivateProject)

	pair := startV1Pair(t, database.Pool.Config().ConnString(), baseServer, startV1Roster(t, nil), corpus.Owner)
	ask := func(issue, question string) string {
		t.Helper()
		body, err := json.Marshal(map[string]string{"question": question})
		if err != nil {
			t.Fatalf("encode an ask: %v", err)
		}
		answer := pair.head.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", string(body), asUser(corpus.Owner))
		var asked struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer.body, &asked); answer.status != http.StatusCreated || err != nil || asked.ID == "" {
			t.Fatalf("ask on %s: %s", issue, answer)
		}
		return asked.ID
	}
	for index, issue := range publicOpen[1:] {
		ask(issue, fmt.Sprintf("Question %d of the comparison: which of the two release trains carries this change, and who signs off "+
			"the notes that go out with it once the train has left the station?", index))
	}
	hidden := ask(privateOpen, "Which of the private project's keys rotates first, and is the vault's audit due before it?")
	if answer := pair.head.send(t, http.MethodPut, "/api/v1/asks/"+hidden+"/asked-of", `{"asked_of":"`+corpus.Outsider+`"}`, asUser(corpus.Owner)); answer.status != http.StatusOK {
		t.Fatalf("hand %s's ask to %s: %s", privateOpen, corpus.Outsider, answer)
	}
	cut := time.Now().UTC().Format(time.RFC3339Nano)
	ask(publicOpen[0], "Asked after the cut: does the as_of read leave this question out of the inbox it answers?")

	if answer := pair.head.send(t, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", "", asUser(corpus.Outsider)); answer.status != http.StatusNotFound {
		t.Fatalf("UNKNOWN: %s's read of %s's issues answered %s, want 404: the project is not hidden from him", corpus.Outsider, corpus.PrivateProject, answer)
	}
	transport := &http.Transport{DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	hiddenCount := v1BytesRead{name: "the private project's waiting count", path: "/api/v1/projects/" + corpus.PrivateProject + "/asks/waiting-count"}
	if answer := readV1Bytes(t, client, pair.base, corpus.Outsider, hiddenCount); answer.status != http.StatusOK || string(answer.body) != "{\"count\":1}\n" {
		t.Fatalf("UNKNOWN: the base answered GET %s as %s %d %q, want 200 {\"count\":1}: the handed ask does not wait on him",
			hiddenCount.path, corpus.Outsider, answer.status, answer.body)
	}

	atCut := "as_of=" + url.QueryEscape(cut)
	atHistoric := "as_of=" + url.QueryEscape(v1CompareCut)
	gzipped := http.Header{"Accept-Encoding": {"gzip"}}
	reads := []v1BytesRead{
		{name: "the waiting count", path: "/api/v1/me/asks/waiting-count"},
		{name: "the public project's waiting count", path: "/api/v1/projects/" + corpus.PublicProject + "/asks/waiting-count"},
		hiddenCount,
		{name: "a missing project's waiting count", path: "/api/v1/projects/NOPE/asks/waiting-count"},
		{name: "the references to an issue of the private project", path: "/api/v1/references?to=" + url.QueryEscape("dispatch://"+privateOpen)},
		{name: "the references from the issue above the hidden one", path: "/api/v1/references?from=" + url.QueryEscape("dispatch://"+corpus.AboveHidden)},
		{name: "the mentions of the tree's root since 0", path: "/api/v1/references?since=0&to=" + url.QueryEscape("dispatch://"+corpus.Root)},
		{name: "the event log's first page", path: "/api/v1/events/log?after=0&limit=100"},
		{name: "the event log after the seed", path: "/api/v1/events/log?after=" + strconv.FormatInt(seededThrough, 10)},
		{name: "the event log after the seed at the cut", path: "/api/v1/events/log?after=" + strconv.FormatInt(seededThrough, 10) + "&" + atCut},
		{name: "the inbox", path: "/api/v1/inbox"},
		{name: "the inbox in gzip", path: "/api/v1/inbox", header: gzipped},
		{name: "the inbox at the cut", path: "/api/v1/inbox?" + atCut},
		{name: "the inbox at the cut in gzip", path: "/api/v1/inbox?" + atCut, header: gzipped},
	}
	for _, issue := range []struct{ what, key string }{
		{"a public issue with explicit components", explicit},
		{"a public issue that inherits its parent's components", inherited},
		{"an issue of the private project", private},
	} {
		reads = append(reads,
			v1BytesRead{name: issue.what, path: "/api/v1/issues/" + issue.key},
			v1BytesRead{name: issue.what + " at the cut", path: "/api/v1/issues/" + issue.key + "?" + atCut},
			v1BytesRead{name: issue.what + " at the seed's cut", path: "/api/v1/issues/" + issue.key + "?" + atHistoric},
		)
	}
	compared, identical, gzippedHead, gzippedBase := 0, 0, 0, 0
	for _, login := range []string{corpus.Owner, corpus.Outsider} {
		first := readV1Bytes(t, client, pair.head, login, v1BytesRead{name: "the inbox", path: "/api/v1/inbox"})
		tag := first.header.Get("ETag")
		if tag == "" {
			t.Fatalf("UNKNOWN: the head's GET /api/v1/inbox as %s answered %d with no ETag, so its If-None-Match read compares nothing", login, first.status)
		}
		tagged := v1BytesRead{name: "the inbox with the tag the head answered", path: "/api/v1/inbox", header: http.Header{"If-None-Match": {tag}}}
		for _, read := range append(slices.Clone(reads), tagged) {
			head := readV1Bytes(t, client, pair.head, login, read)
			base := readV1Bytes(t, client, pair.base, login, read)
			compared++
			if head.header.Get("Content-Encoding") == "gzip" {
				gzippedHead++
			}
			if base.header.Get("Content-Encoding") == "gzip" {
				gzippedBase++
			}
			if read.name == tagged.name && head.status != http.StatusNotModified {
				t.Errorf("UNKNOWN: the head answered %s as %s %d, want 304: the read compares no conditional answer", read.name, login, head.status)
			}
			if difference := v1BytesDifference(head, base); difference != "" {
				t.Errorf("GET %s (%s) as %s: %s", read.path, read.name, login, difference)
				continue
			}
			identical++
		}
	}
	if gzippedHead == 0 || gzippedBase == 0 {
		t.Errorf("UNKNOWN: %d of the head's answers and %d of the base's came in gzip, want some of each: the gzip reads compare no compressed answer", gzippedHead, gzippedBase)
	}
	t.Logf("the head is this tree's build, the base %s: %d reads compared, %d identical (%d of the head's answers and %d of the base's came in gzip)",
		baseServer, compared, identical, gzippedHead, gzippedBase)
}
