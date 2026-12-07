//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// The c-across steps read Dispatch's answer for issues of any projects, POST /api/v1/delivery-rank,
// beside one daemon for each project the paragraph names.

const rankAcrossPath = "/api/v1/delivery-rank"

// rankAcross is Dispatch's answer for issues of any projects: their order, highest first, or why
// it could not be read.
type rankAcross struct {
	Order []struct {
		Issue      string `json:"issue"`
		Inherits   bool   `json:"inherits"`
		RankSource string `json:"rank_source"`
	} `json:"order"`
	Unread *struct {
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
// b2. A caller that cannot read H asks for h, and Dispatch answers as it answers a key no issue
// holds, naming neither. For that caller the answer for a1, b1 and b2 lists b1, a1, b2, as if h did
// not exist: b2 takes no rank from h, the answer has no hidden_inputs member, and it holds no key,
// title or sequence of h, and no key of H. For a caller that can read H it lists b2 above b1, by the
// rank b2 takes from h.
func (p *deliveryRankProof) acrossScope() {
	board, credential := p.scopedRankBoard()
	a, b, h := board.project("A", 1), board.project("B", 1), board.project("H", 1)
	const hiddenTitle = "Confidential ledger reconciliation"
	b1 := b.file("b1: highest of the three", 2, nil)
	b2 := b.file("b2: lowest of the three, blocks h", 2, nil)
	a1 := a.file("a1: between the two of B", 2, nil)
	hidden := h.file(hiddenTitle, 2, map[string]any{"blocked_by": []string{b2.Key}})
	board.order(hidden, b1, a1, b2)
	// Production ownership routes require a signed-in team owner. Set the fixture project's
	// visibility in the isolated database, as the rank API fixture does.
	if _, err := board.pool.Exec(p.t.Context(), `update projects set visibility='private' where key=$1`, h.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	// Make the private input's sequence distinguishable from each visible sequence on the wire.
	const hiddenSeq = 800001123
	if _, err := board.pool.Exec(p.t.Context(), `update issues set last_seq=$1 where key=$2`, hiddenSeq, hidden.Key); err != nil {
		p.t.Fatal(err)
	}
	board.boot(a, b, h)
	_, cannotRead := credential(b.cfg.Project)
	_, canRead := credential(h.cfg.Project)
	noPrivate := func(body []byte) {
		p.t.Helper()
		for _, value := range []string{hidden.Key, hiddenTitle, strconv.Itoa(hiddenSeq), h.cfg.Project} {
			if bytes.Contains(body, []byte(value)) {
				p.t.Fatalf("the answer across projects names private input %q: %s", value, body)
			}
		}
	}

	refused, refusedBody := board.across(cannotRead, hidden.Key)
	noPrivate(refusedBody)
	missing, _ := board.across(cannotRead, b.cfg.Project+"-999999")
	if refused.Unread == nil || missing.Unread == nil || *refused.Unread != *missing.Unread || refused.Order != nil {
		p.t.Fatalf("Dispatch answers %s, of a project the caller cannot read, with %+v, and a key no issue holds with %+v; want one unread answer", hidden.Key, refused.Unread, missing.Unread)
	}
	p.note("a credential that names only %s asked for %s and for a key no issue holds: both unread %q", b.cfg.Project, hidden.Key, refused.Unread.Code)

	unlent, unlentBody := board.across(cannotRead, a1.Key, b1.Key, b2.Key)
	board.ordered(unlent, []scratchIssue{b1, a1, b2}, nil)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(unlentBody, &members); err != nil {
		p.t.Fatal(err)
	}
	if _, set := members["hidden_inputs"]; set {
		p.t.Fatalf("the answer across projects for a caller that cannot read %s sets hidden_inputs: %s", h.cfg.Project, unlentBody)
	}
	noPrivate(unlentBody)
	p.note("for a credential that names only %s, %s takes no rank from %s's issue: no hidden_inputs, and no key, title or sequence of it", b.cfg.Project, b2.Key, h.cfg.Project)

	lent, _ := board.across(canRead, a1.Key, b1.Key, b2.Key)
	board.ordered(lent, []scratchIssue{b2, b1, a1}, map[string]string{b2.Key: hidden.Key})
	p.note("for a credential that names %s, %s ranks above %s by the rank it takes from %s", h.cfg.Project, b2.Key, b1.Key, hidden.Key)
}
