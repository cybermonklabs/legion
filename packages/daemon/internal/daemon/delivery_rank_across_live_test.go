//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The c-across steps read Dispatch's answer for issues of any projects, POST /api/v1/delivery-rank,
// beside one daemon for each project the paragraph names.

const rankAcrossPath = "/api/v1/delivery-rank"

type rankAcrossLink struct {
	Issue     string `json:"issue"`
	BlockedBy string `json:"blocked_by"`
}

type rankPullRequestRef struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
}

type rankStackRef struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Trunk      string `json:"trunk"`
}

type rankStackLending struct {
	Issue             string             `json:"issue"`
	PullRequest       rankPullRequestRef `json:"pull_request"`
	Lender            string             `json:"lender"`
	LenderPullRequest rankPullRequestRef `json:"lender_pull_request"`
	Stack             rankStackRef       `json:"stack"`
	PassAt            time.Time          `json:"pass_at"`
}

// rankAcross is Dispatch's answer for issues of any projects: their order, highest first, or why
// it could not be read.
type rankAcross struct {
	Order []struct {
		Issue        string           `json:"issue"`
		Inherits     bool             `json:"inherits"`
		RankSource   string           `json:"rank_source"`
		RankChain    []rankAcrossLink `json:"rank_chain"`
		RankInputs   []string         `json:"rank_inputs"`
		DoneBoundary []string         `json:"done_boundary"`
	} `json:"order"`
	StackLending []rankStackLending `json:"stack_lending"`
	Unread       *struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"unread"`
	ReadAt time.Time `json:"read_at"`
}

func (a rankAcross) keys() []string {
	keys := make([]string, 0, len(a.Order))
	for _, entry := range a.Order {
		keys = append(keys, entry.Issue)
	}
	return keys
}

// across asks Dispatch for the order of keys with credential, and answers the answer and its bytes.
func (b *rankBoardRig) across(credential func(*http.Request), keys ...string) (rankAcross, []byte) {
	b.t.Helper()
	status, body := dispatchAnswerWith(b.t, b.server.base, http.MethodPost, rankAcrossPath, map[string][]string{"issues": keys}, credential)
	var answer rankAcross
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || answer.ReadAt.IsZero() {
		b.t.Fatalf("POST %s for %v: HTTP %d %s (%v)", rankAcrossPath, keys, status, body, err)
	}
	b.note("POST %s for %v: %s", rankAcrossPath, keys, body)
	return answer, body
}

// ordered holds that answer lists want, highest first, and that only inherits[key] inherits, from
// the issue it names, where the caller can read that issue.
func (b *rankBoardRig) ordered(answer rankAcross, want []scratchIssue, inherits map[string]string) {
	b.t.Helper()
	if answer.Unread != nil || !slices.Equal(answer.keys(), issueKeys(want)) {
		b.t.Fatalf("the answer across projects lists %v (unread %+v), want %v", answer.keys(), answer.Unread, issueKeys(want))
	}
	for _, entry := range answer.Order {
		source, inherited := inherits[entry.Issue]
		if entry.Inherits != inherited || entry.RankSource != source {
			b.t.Fatalf("the answer across projects says %s inherits %v from %q, want %v from %q", entry.Issue, entry.Inherits, entry.RankSource, inherited, source)
		}
	}
}

func (b *rankBoardRig) boot(projects ...*rankProject) {
	for _, r := range projects {
		r.boot()
	}
}

// acrossOrder is c-across's order paragraph: a1 of A stands between b1 and b2 of B in the one board
// order, and the answer for a1, b1 and b2 lists b1, a1, b2. Each priority runs against the order.
func (p *deliveryRankProof) acrossOrder() {
	board := p.board()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	a1 := a.file("a1: between the two of B", 2, nil)
	b1 := b.file("b1: highest of the three", 3, nil)
	b2 := b.file("b2: lowest of the three", 1, nil)
	board.order(b1, a1, b2)
	answer, _ := board.across(signedInAsThePerson, a1.Key, b1.Key, b2.Key)
	board.ordered(answer, []scratchIssue{b1, a1, b2}, nil)
}

// acrossTie is c-across's tie paragraph: a2 of A and b3 of B have one board rank string, b3 was
// created first, and the answer lists b3 before a2, whatever their keys. Dispatch gives the first
// issue of every project one rank string, and each project here is new, so b3 and a2 are each the
// first issue of its project, and a2's key sorts before b3's.
func (p *deliveryRankProof) acrossTie() {
	board := p.board()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	b3 := b.file("b3: created first", 2, nil)
	a2 := a.file("a2: created second", 2, nil)
	tie := board.places(b3, a2)
	if tie[0].Rank != tie[1].Rank || !(a2.Key < b3.Key) {
		p.t.Fatalf("want one board rank string on %s and %s and %s's key first: %+v", b3.Key, a2.Key, a2.Key, tie)
	}
	answer, _ := board.across(signedInAsThePerson, a2.Key, b3.Key)
	board.ordered(answer, []scratchIssue{b3, a2}, nil)
}

// acrossInheritance is c-across's inheritance paragraph: a1 of A, between b1 and b2 of B, is an
// unfinished prerequisite of b0 of B, which is above b1. The answer lists a1 before b1 and names
// a1 as inheriting b0's rank.
func (p *deliveryRankProof) acrossInheritance() {
	board := p.board()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	b0 := b.file("b0: dependent above b1", 2, nil)
	b1 := b.file("b1: under b0", 2, nil)
	b2 := b.file("b2: under a1", 2, nil)
	a1 := a.file("a1: prerequisite of b0", 2, nil)
	board.order(b0, b1, a1, b2)
	b.patch(b0.Key, asPerson, map[string]any{"blocked_by": []string{a1.Key}})
	p.note("%s is blocked by %s", b0.Key, a1.Key)
	answer, _ := board.across(signedInAsThePerson, a1.Key, b1.Key, b2.Key)
	board.ordered(answer, []scratchIssue{a1, b1, b2}, map[string]string{a1.Key: b0.Key})
}

// acrossScope is c-across's scope paragraph, from a fresh order fixture: a1 of A between b1 and b2
// of B, with no link from b0 to a1. Project H is private, and its issue h, above b1, is blocked by
// b2. The step runs for two callers that cannot read H: a credential that names B alone, and a
// person's credential with no project scope whose person is not on H. Each asks for h on the route
// across projects and on H's own route, and Dispatch answers as it answers a key that nothing
// holds. For each, the answer across projects for a1, b1 and b2 lists b1, a1, b2, and B's own
// route for b1 and b2 lists b1, b2, as if h did not exist: b2 takes no rank from h, neither answer
// sets hidden_inputs, and neither holds a key, title or sequence of h or the key of H. For H's
// owner, at a browser, both answers list b2 above b1, by the rank b2 takes from h.
func (p *deliveryRankProof) acrossScope() {
	board, credentials := p.scopedRankBoard("", nil)
	a, b, h := board.project("A", 1), board.project("B", 1), board.project("H", 1)
	const hiddenTitle = "Confidential ledger reconciliation"
	b1 := b.file("b1: highest of the three", 2, nil)
	b2 := b.file("b2: lowest of the three, blocks h", 2, nil)
	a1 := a.file("a1: between the two of B", 2, nil)
	hidden := h.file(hiddenTitle, 2, map[string]any{"blocked_by": []string{b2.Key}})
	board.order(hidden, b1, a1, b2)
	// The browser owner is the positive control for the rank reads. H's daemon acts for a
	// different person, who also needs access to read the label history at boot.
	if _, err := board.pool.Exec(p.t.Context(), `
		with private as (
			update projects set visibility='private', owner='smoke' where key=$1 returning key
		)
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $2, '{"kind":"user","id":"smoke"}' from private
	`, h.cfg.Project, scratchBrokerOperator); err != nil {
		p.t.Fatal(err)
	}
	// Make the private input's sequence distinguishable from each visible sequence on the wire.
	const hiddenSeq = 800001123
	if _, err := board.pool.Exec(p.t.Context(), `update issues set last_seq=$1 where key=$2`, hiddenSeq, hidden.Key); err != nil {
		p.t.Fatal(err)
	}
	board.boot(a, b, h)
	_, scoped := credentials.scoped(b.cfg.Project)
	// No people row or access list names this person, so Dispatch reads them as a full member, who
	// sees the public projects A and B and not H.
	_, person := credentials.person("stranger@example.test")
	noPrivate := func(body []byte) {
		p.t.Helper()
		for _, value := range []string{hidden.Key, hiddenTitle, strconv.Itoa(hiddenSeq), h.cfg.Project} {
			if bytes.Contains(body, []byte(value)) {
				p.t.Fatalf("a rank answer names private input %q: %s", value, body)
			}
		}
	}
	missingProject := "N" + randomSuffix(p.t)[:8]
	missingIssue := missingProject + "-1"
	projectRoute := func(project string) string { return "/api/v1/projects/" + project + "/delivery-rank" }
	// answered is Dispatch's answer to a rank request with credential, but for read_at, the moment
	// of the read, which differs between any two requests.
	answered := func(credential func(*http.Request), path string, body any) (int, []byte) {
		p.t.Helper()
		status, raw := dispatchAnswerWith(p.t, board.server.base, http.MethodPost, path, body, credential)
		noPrivate(raw)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			p.t.Fatalf("POST %s: HTTP %d %s (%v)", path, status, raw, err)
		}
		delete(members, "read_at")
		kept, err := json.Marshal(members)
		if err != nil {
			p.t.Fatal(err)
		}
		return status, kept
	}
	// bRank is B's own decision for b1 and b2, read with credential, which must be the one band all
	// starting want, and its bytes.
	bRank := func(who string, credential func(*http.Request), want ...scratchIssue) (record.RankDecision, []byte) {
		p.t.Helper()
		path := projectRoute(b.cfg.Project)
		status, body := dispatchAnswerWith(p.t, board.server.base, http.MethodPost, path, rankRequestBody(b1.Key, b2.Key), credential)
		decision := p.rankDecision(rankExchange{status: status, body: body})
		if len(decision.Bands) != 1 || decision.Bands[0].Band != record.BandAll || !slices.Equal(decision.Bands[0].Starting, issueKeys(want)) {
			p.t.Fatalf("for %s, POST %s for %s and %s lists %+v, want the one band %s starting %v: %s", who, path, b1.Key, b2.Key, decision.Bands, record.BandAll, issueKeys(want), body)
		}
		p.note("for %s, POST %s for %s and %s: %s", who, path, b1.Key, b2.Key, body)
		return decision, body
	}
	cannotRead := func(who string, credential func(*http.Request)) {
		p.t.Helper()
		for _, ask := range []struct {
			path, missingPath string
			body, missingBody any
		}{
			{rankAcrossPath, rankAcrossPath, map[string][]string{"issues": {hidden.Key}}, map[string][]string{"issues": {missingIssue}}},
			{projectRoute(h.cfg.Project), projectRoute(missingProject), rankRequestBody(hidden.Key), rankRequestBody(missingIssue)},
		} {
			status, answer := answered(credential, ask.path, ask.body)
			missingStatus, missing := answered(credential, ask.missingPath, ask.missingBody)
			if status != missingStatus || !bytes.Equal(answer, missing) {
				p.t.Fatalf("for %s, POST %s for %s answers HTTP %d %s, and POST %s for %s, which nothing holds, HTTP %d %s; want one answer", who, ask.path, hidden.Key, status, answer, ask.missingPath, missingIssue, missingStatus, missing)
			}
			p.note("for %s, POST %s for %s answers as POST %s for a key nothing holds: HTTP %d %s", who, ask.path, hidden.Key, ask.missingPath, status, answer)
		}

		unlent, unlentBody := board.across(credential, a1.Key, b1.Key, b2.Key)
		board.ordered(unlent, []scratchIssue{b1, a1, b2}, nil)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(unlentBody, &members); err != nil {
			p.t.Fatal(err)
		}
		if _, set := members["hidden_inputs"]; set {
			p.t.Fatalf("for %s, the answer across projects sets hidden_inputs: %s", who, unlentBody)
		}
		noPrivate(unlentBody)
		decision, decisionBody := bRank(who, credential, b1, b2)
		if decision.HiddenInputs {
			p.t.Fatalf("for %s, %s's decision sets hidden_inputs: %s", who, b.cfg.Project, decisionBody)
		}
		noPrivate(decisionBody)
		p.note("for %s, %s takes no rank from %s's issue on either route: no hidden_inputs, and no key, title or sequence of it", who, b2.Key, h.cfg.Project)
	}
	cannotRead("the credential that names "+b.cfg.Project+" alone", scoped)
	cannotRead("the credential of a person not on "+h.cfg.Project+", with no project scope", person)

	lent, _ := board.across(signedInAsThePerson, a1.Key, b1.Key, b2.Key)
	board.ordered(lent, []scratchIssue{b2, b1, a1}, map[string]string{b2.Key: hidden.Key})
	bRank(h.cfg.Project+"'s owner", signedInAsThePerson, b2, b1)
	p.note("for %s's owner, %s ranks above %s on both routes by the rank it takes from %s", h.cfg.Project, b2.Key, b1.Key, hidden.Key)
}
