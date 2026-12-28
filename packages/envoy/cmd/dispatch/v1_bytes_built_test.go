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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestTheSharedV1ReadsAnswerTheBaseBytes is R3 beyond the issue list: on one seeded
// database, with the asks the head writes on it, a process of this tree's
// envoy-dispatch, which boots first, and one of the envoy-dispatch built at the base commit that
// DISPATCH_BASE_SERVER names, booted second, answer each read below with the same status, the same
// headers that carry the answer (v1AnswerHeaders) and the same body bytes, gzip answers compared
// once decoded, for the corpus's owner and for its outsider.
//
// It does so on two databases. issuelistseed.AccessTree holds a private project, which the owner may read
// and the outsider may not, so the database gives every request of the head the role that the policies
// judge. issuelistseed.Tenth restricts nothing and stands as a release leaves it (storetest.AsReleased), so
// its requests work as the role that no policy judges, and its second project takes the private one's place.
//
// The base shows the outsider rows of the private project in the references to an issue there, the event log, and the
// counts of a public issue with children there. Those reads of his are not compared: the head's answers name no issue of
// the project, where the owner's do.
//
// The reads: both waiting counts, the second project's among them, which the sight gate
// answers AccessTree's outsider as a project that does not exist (sightPath), though an ask handed to him
// waits on him there; the references read, with since= and without; the event log, at the present
// and at a cut; and the issue read of a public issue with explicit components, of one that inherits
// them, of one whose components touch none at the present, whose reason is the text the read
// answers a tree of (the row is written with no event, so a read at a cut sees no such
// attachment), and of an issue of the second project, each at the present, at a cut after the
// seed and at v1CompareCut, without and with `Dispatch-Trees: 1`.
// And the writers every route passes through, on GET /api/v1/inbox, a buffered read that tags its
// answer at /api/v1: in identity and in gzip, with If-None-Match naming the tag the head answered
// first, and at a cut, each with the successor Link and Deprecation. It fails naming the first
// read that differs, with its caller, and how the two answers differ.
//
// It skips, naming the build of the base, where DISPATCH_BASE_SERVER is unset, as CI leaves it.
//
// Base verdict: with the base build as both servers, every compared read is identical, and the outsider finds issues of
// the private project. A head whose /api/v1 project count answers the outsider's read of the private project otherwise
// than the base's 404 fails it, naming that read.
func TestTheSharedV1ReadsAnswerTheBaseBytes(t *testing.T) {
	t.Parallel()
	baseServer := os.Getenv(v1CompareBaseServerEnv)
	if baseServer == "" {
		t.Skip(v1CompareBaseServerEnv + " is unset: it must name an envoy-dispatch built at the base commit, as " +
			`b=$(mktemp -d) && git archive <base commit> packages/envoy | tar -x -C "$b" && go -C "$b/packages/envoy" build -o "$b/envoy-dispatch" ./cmd/dispatch ` +
			"builds one; CI never sets it")
	}
	for name, profile := range map[string]issuelistseed.Profile{"beside a private project": issuelistseed.AccessTree, "as released": issuelistseed.Tenth} {
		t.Run(name, func(t *testing.T) { compareSharedV1Reads(t, baseServer, name, profile) })
	}
}

// sharedV1World names what the shared reads ask of a corpus. The second project is the private one, where the corpus
// hides one from the outsider.
type sharedV1World struct {
	public, second, root, inside, owner, outsider string
	hides                                         bool
	role                                          string
}

func sharedV1WorldOf(corpus issuelistseed.Corpus) sharedV1World {
	if corpus.PrivateProject != "" {
		return sharedV1World{public: corpus.PublicProject, second: corpus.PrivateProject, root: corpus.Root, inside: corpus.AboveHidden,
			owner: corpus.Owner, outsider: corpus.Outsider, hides: true, role: store.RequestRole}
	}
	return sharedV1World{public: corpus.Projects[0].Key, second: corpus.Projects[1].Key, root: corpus.LargestSubtree, inside: corpus.ThreeBelowRoot,
		owner: corpus.PinnedBy, outsider: issuelistseed.Login(1), role: store.OpenRole}
}

func compareSharedV1Reads(t *testing.T, baseServer, name string, profile issuelistseed.Profile) {
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	world := sharedV1WorldOf(corpus)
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
	publicOpen := open(world.public, 4)
	secondOpen := open(world.second, 1)[0]
	explicit := pick("an issue of the public project with explicit components", `
		select i.key from issues i join issue_components c on c.issue_key = i.key
		where i.project_key = $1 and c.mode = 'explicit' and i.created_at < $2
		order by i.key limit 1`, world.public)
	inherited := pick("an issue of the public project that inherits its parent's explicit components", `
		select i.key from issues i
		join issues p on p.key = i.parent_key and p.project_key = i.project_key
		join issue_components c on c.issue_key = p.key and c.mode = 'explicit'
		where i.project_key = $1 and i.created_at < $2
		  and not exists (select 1 from issue_components own where own.issue_key = i.key)
		order by i.key limit 1`, world.public)
	second := pick("an issue of the second project", `
		select key from issues where project_key = $1 and created_at < $2 order by key limit 1`, world.second)
	var none string
	if err := database.Pool.QueryRow(ctx, `
		select i.key from issues i
		where i.project_key = $1 and i.created_at < $2 and i.key <> $3
		  and not exists (select 1 from issue_components own where own.issue_key = i.key)
		order by i.key limit 1`, world.public, historic, inherited).Scan(&none); err != nil {
		t.Fatalf("UNKNOWN: read an issue of the public project with no components row made before %s: %v", v1CompareCut, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', $2)`,
		none, "It touches no **component**: it changes a read alone."); err != nil {
		t.Fatalf("give %s components of mode none: %v", none, err)
	}

	if !world.hides {
		storetest.AsReleased(t, database)
	}
	requests := storetest.RequestAsReleased(t, database)
	storetest.RequireRoleOf(t, requests, name+", before the servers boot", world.role)
	pair := startV1Pair(t, database.Pool.Config().ConnString(), baseServer, startV1Roster(t, nil), world.owner)
	ask := func(issue, question string) string {
		t.Helper()
		body, err := json.Marshal(map[string]string{"question": question})
		if err != nil {
			t.Fatalf("encode an ask: %v", err)
		}
		answer := pair.head.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", string(body), asUser(world.owner))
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
	handedOn := ask(secondOpen, "Which of the second project's keys rotates first, and is the vault's audit due before it?")
	show := func(visibility string) {
		t.Helper()
		if !world.hides {
			return
		}
		if _, err := database.Pool.Exec(ctx, `update projects set visibility = $2 where key = $1`, world.second, visibility); err != nil {
			t.Fatalf("make %s %s: %v", world.second, visibility, err)
		}
	}
	// Nobody may hand an ask to a person who cannot read it, so he gets it while the project is public.
	show("public")
	handed := pair.head.send(t, http.MethodPut, "/api/v1/asks/"+handedOn+"/asked-of", `{"asked_of":"`+world.outsider+`"}`, asUser(world.owner))
	show("private")
	var handedTo struct {
		WaitingOnPerson string `json:"waiting_on_person"`
	}
	if err := json.Unmarshal(handed.body, &handedTo); handed.status != http.StatusOK || err != nil {
		t.Fatalf("hand %s's ask to %s: %s", secondOpen, world.outsider, handed)
	}
	if handedTo.WaitingOnPerson != world.outsider {
		t.Fatalf("UNKNOWN: the hand-on of %s's ask answered waiting_on_person=%q, want %s: no count of his would hold the ask whatever the access rule",
			secondOpen, handedTo.WaitingOnPerson, world.outsider)
	}
	cut := time.Now().UTC().Format(time.RFC3339Nano)
	ask(publicOpen[0], "Asked after the cut: does the as_of read leave this question out of the inbox it answers?")

	secondCount := v1CompareRead{name: "the second project's waiting count", path: "/api/v1/projects/" + world.second + "/asks/waiting-count"}
	if world.hides {
		if answer := pair.head.send(t, http.MethodGet, "/api/v2/projects/"+world.second+"/issues", "", asUser(world.outsider)); answer.status != http.StatusNotFound {
			t.Fatalf("UNKNOWN: %s's read of %s's issues answered %s, want 404: the project is not hidden from him", world.outsider, world.second, answer)
		}
		outsiders := secondCount
		outsiders.login = world.outsider
		if answer := pair.reader.read(t, pair.base, outsiders); answer.cut != nil || answer.status != http.StatusNotFound || !bytes.Contains(answer.body, []byte(`"code":"PROJECT_NOT_FOUND"`)) {
			t.Fatalf("UNKNOWN: the base answered GET %s as %s %d %q (%v), want 404 PROJECT_NOT_FOUND: the base does not hide the project from him",
				secondCount.path, world.outsider, answer.status, answer.body, answer.cut)
		}
	}

	atCut := "as_of=" + url.QueryEscape(cut)
	atHistoric := "as_of=" + url.QueryEscape(v1CompareCut)
	reads := []v1CompareRead{
		{name: "the waiting count", path: "/api/v1/me/asks/waiting-count"},
		{name: "the public project's waiting count", path: "/api/v1/projects/" + world.public + "/asks/waiting-count"},
		secondCount,
		{name: "a missing project's waiting count", path: "/api/v1/projects/NOPE/asks/waiting-count"},
		{name: "the references from an issue inside the tree", path: "/api/v1/references?from=" + url.QueryEscape("dispatch://"+world.inside)},
		{name: "the mentions of the tree's root since 0", path: "/api/v1/references?since=0&to=" + url.QueryEscape("dispatch://"+world.root)},
		{name: "the inbox", path: "/api/v1/inbox"},
		{name: "the inbox in gzip", path: "/api/v1/inbox", gzip: true},
		{name: "the inbox at the cut", path: "/api/v1/inbox?" + atCut},
		{name: "the inbox at the cut in gzip", path: "/api/v1/inbox?" + atCut, gzip: true},
	}
	ofBoth := []v1CompareRead{
		{name: "the references to an issue of the second project", path: "/api/v1/references?to=" + url.QueryEscape("dispatch://"+secondOpen)},
		{name: "the event log's first page", path: "/api/v1/events/log?after=0&limit=100"},
		{name: "the event log after the seed", path: "/api/v1/events/log?after=" + strconv.FormatInt(seededThrough, 10)},
		{name: "the event log after the seed at the cut", path: "/api/v1/events/log?after=" + strconv.FormatInt(seededThrough, 10) + "&" + atCut},
	}
	for _, issue := range []struct{ what, key string }{
		{"a public issue with explicit components", explicit},
		{"a public issue that inherits its parent's components", inherited},
		{"a public issue with a row of mode none and no event of it", none},
		{"an issue of the second project", second},
	} {
		into := &ofBoth
		if issue.key == second {
			into = &reads
		}
		for _, trees := range []bool{false, true} {
			what := issue.what
			if trees {
				what += " with Dispatch-Trees: 1"
			}
			*into = append(*into,
				v1CompareRead{name: what, path: "/api/v1/issues/" + issue.key, trees: trees},
				v1CompareRead{name: what + " at the cut", path: "/api/v1/issues/" + issue.key + "?" + atCut, trees: trees},
				v1CompareRead{name: what + " at the seed's cut", path: "/api/v1/issues/" + issue.key + "?" + atHistoric, trees: trees},
			)
		}
	}
	treed := v1CompareRead{name: "the issue whose components touch none with Dispatch-Trees: 1", path: "/api/v1/issues/" + none, trees: true, login: world.owner}
	if answer := pair.reader.read(t, pair.head, treed); answer.status != http.StatusOK || !bytes.Contains(answer.body, []byte(`"components_reason_tree"`)) {
		t.Fatalf("UNKNOWN: the head answered %s %d with no components_reason_tree, so the reads with the header compare no tree: %.300s",
			treed.name, answer.status, answer.body)
	}
	var tally v1Tally
	for _, login := range []string{world.owner, world.outsider} {
		first := pair.reader.read(t, pair.head, v1CompareRead{name: "the inbox as " + login, path: "/api/v1/inbox", login: login})
		tag := first.header.Get("ETag")
		if tag == "" {
			t.Fatalf("UNKNOWN: the head's GET /api/v1/inbox as %s answered %d with no ETag, so its If-None-Match read compares nothing", login, first.status)
		}
		tagged := v1CompareRead{name: "the inbox with the tag the head answered", path: "/api/v1/inbox", ifNoneMatch: tag}
		asLogin := append(slices.Clone(reads), tagged)
		if !world.hides || login == world.owner {
			asLogin = append(asLogin, ofBoth...)
		}
		tally.expected += len(asLogin)
		for _, read := range asLogin {
			read.name += " as " + login
			read.login = login
			c := pair.compare(t, read, nil)
			tally.add(c)
			if read.ifNoneMatch != "" && c.head.status != http.StatusNotModified {
				t.Errorf("UNKNOWN: the head answered %s %d, want 304: the read compares no conditional answer", read.name, c.head.status)
			}
		}
		if !world.hides {
			continue
		}
		var naming []string
		for _, read := range ofBoth {
			read.login = login
			if answer := pair.reader.read(t, pair.head, read); answer.status == http.StatusOK && bytes.Contains(answer.body, []byte(world.second+"-")) {
				naming = append(naming, read.name)
			}
		}
		if sees := login == world.owner; sees != (len(naming) > 0) {
			t.Errorf("%s finds issues of the private project %s in %q, want some: %t", login, world.second, naming, sees)
		}
	}
	if tally.gzippedHead == 0 || tally.gzippedBase == 0 {
		t.Errorf("UNKNOWN: %d of the head's answers and %d of the base's came in gzip, want some of each: the gzip reads compare no compressed answer", tally.gzippedHead, tally.gzippedBase)
	}
	storetest.RequireRoleOf(t, requests, name+", after the reads", world.role)
	tally.report(t, name+", the shared /api/v1 reads of this tree's build and the base "+baseServer)
}
