package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestTheSharedV1ReadsAnswerTheBaseBytes is R3 beyond the issue list: on one seeded
// database (issuelistseed.AccessTree, with the asks the head writes on it) a process of this tree's
// envoy-dispatch, which boots first, and one of the envoy-dispatch built at the base commit that
// DISPATCH_BASE_SERVER names, booted second, answer each read below with the same status, the same
// headers that carry the answer (v1AnswerHeaders) and the same body bytes, gzip answers compared
// once decoded, for the corpus's owner, who may read its private project, and for its outsider, who
// may not. The reads: a project's waiting count, the private project's among them, which the sight gate
// answers the outsider as a project that does not exist (sightPath), though an ask handed to him
// while the project's access list named him waits on him there; the references read, with since=
// and without; the event log, at the present and at a cut; and the issue read of a public issue
// with explicit components, of one that inherits them, of one whose components touch none at the
// present, whose reason is the text the read answers a tree of (the row is written with no event,
// so a read at a cut sees no such attachment), and of an issue of the private project, each at the
// present, at a cut after the seed and at v1CompareCut, without and with `Dispatch-Trees: 1`.
// And the writers every route passes through, on GET /api/v1/inbox, a buffered read that tags its
// answer at /api/v1: in identity and in gzip, with If-None-Match naming the tag the head answered
// first, and at a cut, each with the successor Link and Deprecation. It fails naming the first
// read that differs, with its caller, and how the two answers differ.
//
// It skips, naming the build of the base, where DISPATCH_BASE_SERVER is unset, as CI leaves it.
//
// Base verdict: with the base build as both servers, every read is identical. A head whose /api/v1
// project count answers the outsider's read of the private project otherwise than the base's 404
// fails it, naming that read.
func TestTheSharedV1ReadsAnswerTheBaseBytes(t *testing.T) {
	t.Parallel()
	baseServer := os.Getenv(v1CompareBaseServerEnv)
	if baseServer == "" {
		t.Skip(v1CompareBaseServerEnv + " is unset: it must name an envoy-dispatch built at the base commit, as " +
			`b=$(mktemp -d) && git archive <base commit> packages/envoy dispatch | tar -x -C "$b" && go -C "$b/packages/envoy" build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch ` +
			"builds one (name `dispatch` in the archive only where the base commit has that folder), and the base commit must be legion-envoy-v51.5.9 or later, since an earlier release reads tables that the head's migrations drop; CI never sets it")
	}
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
	var none string
	if err := database.Pool.QueryRow(ctx, `
		select i.key from issues i
		where i.project_key = $1 and i.created_at < $2 and i.key <> $3
		  and not exists (select 1 from issue_components own where own.issue_key = i.key)
		order by i.key limit 1`, corpus.PublicProject, historic, inherited).Scan(&none); err != nil {
		t.Fatalf("UNKNOWN: read an issue of the public project with no components row made before %s: %v", v1CompareCut, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', $2)`,
		none, "It touches no **component**: it changes a read alone."); err != nil {
		t.Fatalf("give %s components of mode none: %v", none, err)
	}

	pair := startV1Pair(t, database.Pool.Config().ConnString(), baseServer, startV1Roster(t, nil), corpus.Owner)
	ask := func(issue string, question map[string]string) string {
		t.Helper()
		body, err := json.Marshal(question)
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
		ask(issue, map[string]string{"question": fmt.Sprintf("Question %d of the comparison: which of the two release trains carries this change, and who signs off "+
			"the notes that go out with it once the train has left the station?", index)})
	}
	hidden := ask(privateOpen, map[string]string{
		"question": "Which of the private project's keys rotates first, and is the vault's audit due before it?", "asked_of": corpus.Owner,
	})
	list := func(what, statement string, args ...any) {
		t.Helper()
		if written, err := database.Pool.Exec(ctx, statement, args...); err != nil || written.RowsAffected() != 1 {
			t.Fatalf("%s %s's access list: %d rows written, %v", what, corpus.PrivateProject, written.RowsAffected(), err)
		}
	}
	list("put "+corpus.Outsider+" on", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))`, corpus.PrivateProject, corpus.Outsider, corpus.Owner)
	if answer := pair.head.send(t, http.MethodPut, "/api/v1/asks/"+hidden+"/asked-of", `{"asked_of":"`+corpus.Outsider+`"}`, asUser(corpus.Owner)); answer.status != http.StatusOK {
		t.Fatalf("hand %s's ask to %s: %s", privateOpen, corpus.Outsider, answer)
	}
	list("take "+corpus.Outsider+" off", `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
		corpus.PrivateProject, corpus.Outsider)
	waiting := pair.head.send(t, http.MethodGet, "/api/v1/asks/"+hidden, "", asUser(corpus.Owner))
	var handed struct {
		Ask struct {
			WaitingOnPerson string `json:"waiting_on_person"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(waiting.body, &handed); waiting.status != http.StatusOK || err != nil {
		t.Fatalf("read %s's ask: %s", privateOpen, waiting)
	}
	if handed.Ask.WaitingOnPerson != corpus.Outsider {
		t.Fatalf("UNKNOWN: %s's ask answers waiting_on_person=%q, want %s: no count of his would hold the ask whatever the access rule",
			privateOpen, handed.Ask.WaitingOnPerson, corpus.Outsider)
	}
	cut := time.Now().UTC().Format(time.RFC3339Nano)
	ask(publicOpen[0], map[string]string{"question": "Asked after the cut: does the as_of read leave this question out of the inbox it answers?"})

	if answer := pair.head.send(t, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", "", asUser(corpus.Outsider)); answer.status != http.StatusNotFound {
		t.Fatalf("UNKNOWN: %s's read of %s's issues answered %s, want 404: the project is not hidden from him", corpus.Outsider, corpus.PrivateProject, answer)
	}
	hiddenCount := v1CompareRead{name: "the private project's waiting count", path: "/api/v1/projects/" + corpus.PrivateProject + "/asks/waiting-count"}
	outsiders := hiddenCount
	outsiders.login = corpus.Outsider
	if answer := pair.reader.read(t, pair.base, outsiders); answer.cut != nil || answer.status != http.StatusNotFound || !bytes.Contains(answer.body, []byte(`"code":"PROJECT_NOT_FOUND"`)) {
		t.Fatalf("UNKNOWN: the base answered GET %s as %s %d %q (%v), want 404 PROJECT_NOT_FOUND: the base does not hide the project from him",
			hiddenCount.path, corpus.Outsider, answer.status, answer.body, answer.cut)
	}

	atCut := "as_of=" + url.QueryEscape(cut)
	atHistoric := "as_of=" + url.QueryEscape(v1CompareCut)
	reads := []v1CompareRead{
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
		{name: "the inbox in gzip", path: "/api/v1/inbox", gzip: true},
		{name: "the inbox at the cut", path: "/api/v1/inbox?" + atCut},
		{name: "the inbox at the cut in gzip", path: "/api/v1/inbox?" + atCut, gzip: true},
	}
	for _, issue := range []struct{ what, key string }{
		{"a public issue with explicit components", explicit},
		{"a public issue that inherits its parent's components", inherited},
		{"a public issue with a row of mode none and no event of it", none},
		{"an issue of the private project", private},
	} {
		for _, trees := range []bool{false, true} {
			what := issue.what
			if trees {
				what += " with Dispatch-Trees: 1"
			}
			reads = append(reads,
				v1CompareRead{name: what, path: "/api/v1/issues/" + issue.key, trees: trees},
				v1CompareRead{name: what + " at the cut", path: "/api/v1/issues/" + issue.key + "?" + atCut, trees: trees},
				v1CompareRead{name: what + " at the seed's cut", path: "/api/v1/issues/" + issue.key + "?" + atHistoric, trees: trees},
			)
		}
	}
	treed := v1CompareRead{name: "the issue whose components touch none with Dispatch-Trees: 1", path: "/api/v1/issues/" + none, trees: true, login: corpus.Owner}
	if answer := pair.reader.read(t, pair.head, treed); answer.status != http.StatusOK || !bytes.Contains(answer.body, []byte(`"components_reason_tree"`)) {
		t.Fatalf("UNKNOWN: the head answered %s %d with no components_reason_tree, so the reads with the header compare no tree: %.300s",
			treed.name, answer.status, answer.body)
	}
	var tally v1Tally
	for _, login := range []string{corpus.Owner, corpus.Outsider} {
		first := pair.reader.read(t, pair.head, v1CompareRead{name: "the inbox as " + login, path: "/api/v1/inbox", login: login})
		tag := first.header.Get("ETag")
		if tag == "" {
			t.Fatalf("UNKNOWN: the head's GET /api/v1/inbox as %s answered %d with no ETag, so its If-None-Match read compares nothing", login, first.status)
		}
		tagged := v1CompareRead{name: "the inbox with the tag the head answered", path: "/api/v1/inbox", ifNoneMatch: tag}
		asLogin := append(slices.Clone(reads), tagged)
		tally.expected += len(asLogin)
		for _, read := range asLogin {
			read.name += " as " + login
			read.login = login
			c := pair.compare(t, read)
			tally.add(c)
			if read.ifNoneMatch != "" && c.head.status != http.StatusNotModified {
				t.Errorf("UNKNOWN: the head answered %s %d, want 304: the read compares no conditional answer", read.name, c.head.status)
			}
		}
	}
	if tally.gzippedHead == 0 || tally.gzippedBase == 0 {
		t.Errorf("UNKNOWN: %d of the head's answers and %d of the base's came in gzip, want some of each: the gzip reads compare no compressed answer", tally.gzippedHead, tally.gzippedBase)
	}
	tally.report(t, "the shared /api/v1 reads of this tree's build and the base "+baseServer)
}
