//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rankSourceWant describes the complete blocked_by explanation of one requested key.
// Empty expected slices still require present, non-null arrays on the wire.
type rankSourceWant struct {
	issue        scratchIssue
	source       string
	chain        []rankAcrossLink
	inputs, done []string
}

func (b *rankBoardRig) sources(stage string, answer rankAcross, want ...rankSourceWant) {
	b.t.Helper()
	issues := make([]scratchIssue, len(want))
	inherits := map[string]string{}
	for i, entry := range want {
		issues[i] = entry.issue
		if entry.source != "" {
			inherits[entry.issue.Key] = entry.source
		}
	}
	b.ordered(answer, issues, inherits)
	for i, entry := range answer.Order {
		expected := want[i]
		if entry.RankChain == nil || !slices.Equal(entry.RankChain, expected.chain) {
			b.t.Fatalf("%s: %s rank_chain = %+v (nil %t), want exactly %+v", stage, entry.Issue, entry.RankChain, entry.RankChain == nil, expected.chain)
		}
		if entry.RankInputs == nil || !slices.Equal(entry.RankInputs, expected.inputs) {
			b.t.Fatalf("%s: %s rank_inputs = %v (nil %t), want exactly %v", stage, entry.Issue, entry.RankInputs, entry.RankInputs == nil, expected.inputs)
		}
		if entry.DoneBoundary == nil || !slices.Equal(entry.DoneBoundary, expected.done) {
			b.t.Fatalf("%s: %s done_boundary = %v (nil %t), want exactly %v", stage, entry.Issue, entry.DoneBoundary, entry.DoneBoundary == nil, expected.done)
		}
	}
	b.note("%s: exact sources, chains, inputs and done boundaries for %v", stage, answer.keys())
}

// sourceChain reads every key of the readers' H -> M -> N fixture, with both projects' slots
// occupied throughout. Only Dispatch links and status moves change its explanations.
func (p *deliveryRankProof) sourceChain() {
	board := p.board()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	a.putHolder("A's occupant keeps the source chain unfinished")
	b.putHolder("B's occupant keeps the last prerequisite unfinished")
	n := b.file("N: last prerequisite at place 95", 2, nil)
	m := a.file("M: middle prerequisite at place 90", 2, map[string]any{"blocked_by": []string{n.Key}})
	h := a.file("H: dependant at place 5", 2, map[string]any{"blocked_by": []string{m.Key}})
	u := b.file("U: unrelated at place 50", 2, nil)
	board.order(h, u, m, n)
	a.todo(h, m)
	b.todo(n, u)
	a.wait("H held by M and M by N for the source read", func(s api.State) bool {
		return slices.Equal(blockedBy(s, h.Key), []string{m.Key}) && slices.Equal(blockedBy(s, m.Key), []string{n.Key})
	})
	b.line(n, u)
	if !(m.Key < h.Key) {
		p.t.Fatalf("the source fixture needs M's key before H's in byte order: %s, %s", m.Key, h.Key)
	}
	chain := []rankAcrossLink{{Issue: h.Key, BlockedBy: m.Key}, {Issue: m.Key, BlockedBy: n.Key}}
	whole := []rankSourceWant{
		{issue: h},
		{issue: m, source: h.Key, chain: chain[:1], inputs: []string{h.Key}},
		{issue: n, source: h.Key, chain: chain, inputs: []string{m.Key, h.Key}},
		{issue: u},
	}
	read := func(stage string, want ...rankSourceWant) {
		p.t.Helper()
		answer, _ := board.across(signedInAsThePerson, h.Key, m.Key, n.Key, u.Key)
		board.sources(stage, answer, want...)
	}
	read("linked chain", whole...)

	a.patch(m.Key, asPerson, map[string]any{"blocked_by": []string{}})
	read("M to N removed", whole[0], whole[1], rankSourceWant{issue: u}, rankSourceWant{issue: n})

	a.patch(m.Key, asPerson, map[string]any{"blocked_by": []string{n.Key}})
	read("M to N restored", whole...)
	a.setStatus(m.Key, "done")
	read("M done", rankSourceWant{issue: h}, rankSourceWant{issue: u}, rankSourceWant{issue: m}, rankSourceWant{issue: n, done: []string{m.Key}})

	a.setStatus(m.Key, "todo")
	read("M reopened to todo", whole...)
}

// sourcePrivateBoundary compares each unauthorized answer whole before and after the private
// done issue exists. The browser owner is the control that proves the boundary was reached.
func (p *deliveryRankProof) sourcePrivateBoundary() {
	board, credentials := p.scopedRankBoard("", nil)
	b, h := board.project("B", 1), board.project("H", 1)
	n := b.file("N: readable prerequisite of the private boundary", 2, nil)
	d := b.file("D: readable dependant with its own higher place", 2, map[string]any{"blocked_by": []string{n.Key}})
	board.order(d, n)
	// As in acrossScope, only initial visibility and ownership use the isolated database.
	// The browser person smoke owns H; neither of the two other callers belongs to it.
	if _, err := board.pool.Exec(p.t.Context(), `update projects set visibility='private', owner='smoke' where key=$1`, h.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	board.boot(b, h)
	_, scoped := credentials.scoped(b.cfg.Project)
	_, person := credentials.person("stranger@example.test")
	callers := []struct {
		name       string
		credential func(*http.Request)
		before     []byte
	}{
		{name: "the named-project credential", credential: scoped},
		{name: "the unscoped person's credential", credential: person},
	}
	want := []rankSourceWant{
		{issue: d},
		{issue: n, source: d.Key, chain: []rankAcrossLink{{Issue: d.Key, BlockedBy: n.Key}}, inputs: []string{d.Key}},
	}
	for i := range callers {
		answer, raw := board.across(callers[i].credential, n.Key, d.Key)
		board.sources(callers[i].name+" before Q exists", answer, want...)
		callers[i].before = board.rankAnswerWithoutTimes(raw, false)
	}

	const hiddenTitle = "Confidential boundary reconciliation"
	q := h.create(asPerson, hiddenTitle, map[string]any{"force": true, "priority": 2, "blocked_by": []string{n.Key}})
	h.setStatus(q.Key, "done")
	owner, _ := board.across(signedInAsThePerson, n.Key, d.Key)
	authorized := slices.Clone(want)
	authorized[1].done = []string{q.Key}
	board.sources("H's browser owner sees Q on N's done boundary", owner, authorized...)

	for _, caller := range callers {
		answer, raw := board.across(caller.credential, n.Key, d.Key)
		for _, hidden := range []string{q.Key, hiddenTitle, h.cfg.Project} {
			if bytes.Contains(raw, []byte(hidden)) {
				p.t.Fatalf("%s exposes private boundary %q in rank bytes: %s", caller.name, hidden, raw)
			}
		}
		if after := board.rankAnswerWithoutTimes(raw, false); !bytes.Equal(caller.before, after) {
			p.t.Fatalf("%s's complete answer changes because private Q exists (apart from read_at): before %s; after %s", caller.name, caller.before, after)
		}
		board.sources(caller.name+" after Q exists", answer, want...)
	}
}

// sourceStack holds the evaluator's real lease while the reconcile reads V4's changed review.
// L4 must still name the completed pass's lending then: a reader that recomputes from current
// facts would already drop it. Only the next evaluator pass may replace the stored relation.
func (p *deliveryRankProof) sourceStack() {
	board, win := p.windowBoard()
	a := board.project("A", 1)
	a.boot()
	v4 := a.file("V4: ready upper layer at place 10", 2, nil)
	l4 := a.file("L4: lower layer at place 90", 2, nil)
	board.order(v4, l4)
	lower := win.commit(win.base, "L4 edits s", map[string]string{"s.txt": "l4\n"})
	upper := win.commit(lower, "V4 adds its file", map[string]string{"v4.txt": "v4\n"})
	prL := win.open(1, l4, lower, "main", nil)
	prV := win.open(2, v4, upper, "legion/"+l4.Key, &rankWindowStack{Number: 1, Trunk: "main"})
	win.on()
	win.verdicts("L4 and V4 free after a real stack pass", func(v map[int]rankVerdict) bool { return v[1].free() && v[2].free() }, prL, prV)
	// The latest posted run precedes completion; the time polling returned need not.
	var postedAt time.Time
	win.github.mu.Lock()
	for _, run := range win.github.runs {
		if (run.Head == lower || run.Head == upper) && run.CompletedAt.After(postedAt) {
			postedAt = run.CompletedAt
		}
	}
	win.github.mu.Unlock()
	if postedAt.IsZero() {
		p.t.Fatal("the completed stack's posted runs have no completion time")
	}
	testwait.WithinPolling(p.t, rankWindowWait, 50*time.Millisecond, "the stack pass to be complete", func() bool {
		var complete bool
		if err := board.pool.QueryRow(p.t.Context(), `select completed <> '' and pending = '' from merge_window_passes where repo = $1`, rankWindowRepo).Scan(&complete); err != nil {
			p.t.Fatal(err)
		}
		return complete
	})
	release := board.holdWindowLease()
	heldAt := time.Now()
	completed := board.recordedStackPasses(rankWindowRepo)
	answer, _ := board.across(signedInAsThePerson, l4.Key)
	board.sources("stack lending does not change L4's blocked_by order entry", answer, rankSourceWant{issue: l4})
	if answer.StackLending == nil || len(answer.StackLending) != 1 {
		p.t.Fatalf("completed stack pass: stack_lending = %+v (nil %t), want exactly L4 lent V4", answer.StackLending, answer.StackLending == nil)
	}
	stored := answer.StackLending[0]
	want := rankStackLending{Issue: l4.Key, PullRequest: rankPullRequestRef{Repository: rankWindowRepo, Number: 1},
		Lender: v4.Key, LenderPullRequest: rankPullRequestRef{Repository: rankWindowRepo, Number: 2},
		Stack: rankStackRef{Repository: rankWindowRepo, Number: 1, Trunk: "main"}, PassAt: completed[rankWindowRepo]}
	if stored != want || stored.PassAt.IsZero() || stored.PassAt.Before(postedAt) || stored.PassAt.After(heldAt) {
		p.t.Fatalf("completed stack pass: stack_lending = %+v, want %+v with pass_at in [%s, %s]", stored, want, postedAt, heldAt)
	}

	prV.ChangesRequestedAt = time.Now().UTC()
	win.github.put(prV)
	// A restart in the same duty period can skip the full GitHub reconcile.
	// Wait for the next period before restarting; no facts, pass records or lending are edited.
	nextPeriod := time.Now().UTC().Truncate(rankReconcilePeriod).Add(rankReconcilePeriod + time.Second)
	p.note("V4 now has alice's later request for changes; restart for a full reconcile after %s", nextPeriod)
	select {
	case <-time.After(time.Until(nextPeriod)):
	case <-p.t.Context().Done():
		p.t.Fatal("the proof ended before the next real GitHub reconcile period")
	}
	win.on()
	testwait.WithinPolling(p.t, rankWindowWait, 50*time.Millisecond, "the real reconcile to record V4's request for changes", func() bool {
		var changed bool
		if err := board.pool.QueryRow(p.t.Context(), `select exists (select from pull_request_reviews
			where repo = $1 and number = $2 and reviewer = 'alice' and state = 'CHANGES_REQUESTED'
			and commit_sha = $3 and submitted_at >= $4)`, rankWindowRepo, prV.Number, prV.Head, prV.ChangesRequestedAt.Truncate(time.Microsecond)).Scan(&changed); err != nil {
			p.t.Fatal(err)
		}
		return changed
	})
	persisted, _ := board.across(signedInAsThePerson, l4.Key)
	board.sources("V4 unready, no new evaluator pass yet", persisted, rankSourceWant{issue: l4})
	if persisted.StackLending == nil || !slices.Equal(persisted.StackLending, answer.StackLending) {
		p.t.Fatalf("before the next pass, lending must remain exactly the completed pass's stored row, including pass_at: got %+v, want %+v", persisted.StackLending, answer.StackLending)
	}
	release()
	win.judgeAgain()
	cleared, _ := board.across(signedInAsThePerson, l4.Key)
	board.sources("next pass after V4 lost readiness", cleared, rankSourceWant{issue: l4})
	if cleared.StackLending == nil || len(cleared.StackLending) != 0 {
		p.t.Fatalf("next pass after V4 lost readiness: stack_lending = %+v (nil %t), want exactly []", cleared.StackLending, cleared.StackLending == nil)
	}
}

// completedStackPass observes actual verdict posts and then the repository's completed input.
// Its timestamp is a lower bound on pass_at, independent of when polling returns.
func (w *rankWindow) completedStackPass(pulls ...rankWindowPull) time.Time {
	w.t.Helper()
	w.verdicts("all stack layers pass in "+w.repo, func(verdicts map[int]rankVerdict) bool {
		for _, pull := range pulls {
			if !verdicts[pull.Number].free() {
				return false
			}
		}
		return true
	}, pulls...)
	var postedAt time.Time
	for _, pull := range pulls {
		for _, run := range w.github.created(pull.Head) {
			if run.CompletedAt.After(postedAt) {
				postedAt = run.CompletedAt
			}
		}
	}
	if postedAt.IsZero() {
		w.t.Fatal("the stack pass has no posted completion time")
	}
	testwait.WithinPolling(w.t, rankWindowWait, 50*time.Millisecond, "the stack pass to complete in "+w.repo, func() bool {
		var complete bool
		if err := w.board.pool.QueryRow(w.t.Context(), `select completed <> '' and pending = ''
			from merge_window_passes where repo = $1`, w.repo).Scan(&complete); err != nil {
			w.t.Fatal(err)
		}
		return complete
	})
	return postedAt
}

func expectedRankStackLending(lower, lender scratchIssue, repo string, lowerPR, lenderPR, stack int) rankStackLending {
	return rankStackLending{Issue: lower.Key, PullRequest: rankPullRequestRef{Repository: repo, Number: lowerPR},
		Lender: lender.Key, LenderPullRequest: rankPullRequestRef{Repository: repo, Number: lenderPR},
		Stack: rankStackRef{Repository: repo, Number: stack, Trunk: "main"}}
}

// recordedStackPasses reads the completion timestamps independently of the public answer.
// The caller holds the evaluator lease, so every candidate row must name the same pass.
func (b *rankBoardRig) recordedStackPasses(repos ...string) map[string]time.Time {
	b.t.Helper()
	rows, err := b.pool.Query(b.t.Context(), `select repo, min(pass_at), max(pass_at)
		from merge_window_stack_lending where repo = any($1::text[]) group by repo`, repos)
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	completed := map[string]time.Time{}
	for rows.Next() {
		var repo string
		var first, last time.Time
		if err := rows.Scan(&repo, &first, &last); err != nil {
			b.t.Fatal(err)
		}
		if !first.Equal(last) {
			b.t.Fatalf("one repository stores candidates from different completed passes: %s: %s, %s", repo, first, last)
		}
		completed[repo] = first.UTC()
	}
	if err := rows.Err(); err != nil {
		b.t.Fatal(err)
	}
	return completed
}

// requireStoredStackLending compares every field and the array's order, including pass_at
// against the completion timestamp recorded by the actual window, within its observed bounds.
func (b *rankBoardRig) requireStoredStackLending(stage string, answer rankAcross, posted, completed map[string]time.Time, heldAt time.Time, want ...rankStackLending) {
	b.t.Helper()
	if answer.StackLending == nil || len(answer.StackLending) != len(want) {
		b.t.Fatalf("%s: stack_lending = %+v (nil %t), want exactly %+v", stage, answer.StackLending, answer.StackLending == nil, want)
	}
	for i, got := range answer.StackLending {
		expected := want[i]
		expected.PassAt = completed[expected.PullRequest.Repository]
		since := posted[expected.PullRequest.Repository]
		if got != expected || since.IsZero() || got.PassAt.IsZero() || got.PassAt.Before(since) || got.PassAt.After(heldAt) {
			b.t.Fatalf("%s: stack_lending[%d] = %+v, want exactly %+v with pass_at in [%s, %s]", stage, i, got, expected, since, heldAt)
		}
	}
}

// sourceTwoRepositories links L5's second pull request through the normal issue route. The
// actual window reads both repositories through one App and the worker fetches both git origins.
func (p *deliveryRankProof) sourceTwoRepositories() {
	board, win := p.windowBoard()
	other := win.otherRepository("acme/gadgets")
	a, b := board.project("A", 1), board.project("B", 1)
	dispatchCall(p.t, board.server.base, http.MethodPut, "/api/v1/projects/"+b.cfg.Project+"/default-repository",
		map[string]string{"repo": other.repo}, nil)
	board.boot(a, b)
	l5 := a.file("L5: lower issue with two repositories", 2, nil)
	v5 := a.file("V5: ready lender in widgets", 2, nil)
	vOther := b.file("V5: ready lender in gadgets", 2, nil)
	board.order(v5, vOther, l5)
	a.patch(l5.Key, asPerson, map[string]any{"external_links": []map[string]string{
		{"url": "https://github.com/" + other.repo + "/pull/1"},
	}})
	openStack := func(w *rankWindow, upper scratchIssue, stack int) []rankWindowPull {
		lowerHead := w.commit(w.base, "L5 adds its file", map[string]string{"l5.txt": "lower\n"})
		upperHead := w.commit(lowerHead, "the upper layer adds its file", map[string]string{"upper.txt": upper.Key + "\n"})
		return []rankWindowPull{
			w.open(1, l5, lowerHead, "main", nil),
			w.open(2, upper, upperHead, "legion/"+l5.Key, &rankWindowStack{Number: stack, Trunk: "main"}),
		}
	}
	widgets, gadgets := openStack(win, v5, 21), openStack(other, vOther, 22)
	win.on()
	posted := map[string]time.Time{win.repo: win.completedStackPass(widgets...), other.repo: other.completedStackPass(gadgets...)}
	release := board.holdWindowLease()
	defer release()
	heldAt := time.Now()
	completed := board.recordedStackPasses(win.repo, other.repo)
	answer, _ := board.across(signedInAsThePerson, l5.Key)
	board.sources("two repositories leave L5's order entry unchanged", answer, rankSourceWant{issue: l5})
	board.requireStoredStackLending("two repositories keep both lower pull requests", answer, posted, completed, heldAt,
		expectedRankStackLending(l5, vOther, other.repo, 1, 2, 22),
		expectedRankStackLending(l5, v5, win.repo, 1, 2, 21))
}

// sourceHiddenStackLending proves visibility of both endpoints and of the transitive inputs
// that choose among readable lenders, using only candidates stored by actual completed passes.
func (p *deliveryRankProof) sourceHiddenStackLending() {
	win := p.windowFixture()
	board, credentials := p.scopedRankBoard("", []string{"DISPATCH_GITHUB_API_BASE=" + win.github.url,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64=" + scratchAppKey(p.t)})
	win.board = board
	a, h := board.project("A", 1), board.project("H", 1)
	board.boot(a, h)
	privateLower := h.file("Private lower layer", 2, nil)
	publicUpper := a.file("Readable lender to the private lower layer", 2, nil)
	onlyPrivate := a.file("Readable lower layer with only a private lender", 2, nil)
	privateUpper := h.file("Private lender", 2, nil)
	l6 := a.file("L6: readable lower layer at place 90", 2, nil)
	u1 := a.file("U1: readable lender at place 30", 2, nil)
	u2 := a.file("U2: readable lender at place 20", 2, nil)
	hiddenRank := h.file("H: private dependant at place 1", 2, map[string]any{"blocked_by": []string{u1.Key}})
	l7 := a.file("L7: lower layer with a hidden and a readable lender", 2, nil)
	r7 := a.file("R7: readable lender", 2, nil)
	hiddenMixed := h.file("Private lender beside R7", 2, nil)
	board.order(hiddenRank, hiddenMixed, publicUpper, r7, u2, u1, privateUpper, privateLower, onlyPrivate, l6, l7)
	if _, err := board.pool.Exec(p.t.Context(), `update projects set visibility='private', owner='smoke' where key=$1`, h.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	_, scoped := credentials.scoped(a.cfg.Project)
	_, person := credentials.person("stranger@example.test")
	pulls := []rankWindowPull{}
	openStack := func(lower, upper scratchIssue, lowerPR, upperPR, stack int, file string) {
		lowerHead := win.commit(win.base, "lower layer adds "+file, map[string]string{file: "lower\n"})
		upperHead := win.commit(lowerHead, "upper layer adds "+file, map[string]string{"upper-" + file: "upper\n"})
		pulls = append(pulls, win.open(lowerPR, lower, lowerHead, "main", nil),
			win.open(upperPR, upper, upperHead, "legion/"+lower.Key, &rankWindowStack{Number: stack, Trunk: "main"}))
	}
	openStack(privateLower, publicUpper, 1, 2, 31, "private-lower.txt")
	openStack(onlyPrivate, privateUpper, 3, 4, 32, "private-lender.txt")
	lowerHead := win.commit(win.base, "L6 adds its file", map[string]string{"l6.txt": "lower\n"})
	u1Head := win.commit(lowerHead, "U1 adds its file", map[string]string{"u1.txt": "u1\n"})
	u2Head := win.commit(u1Head, "U2 adds its file", map[string]string{"u2.txt": "u2\n"})
	pulls = append(pulls, win.open(5, l6, lowerHead, "main", nil),
		win.open(6, u1, u1Head, "legion/"+l6.Key, &rankWindowStack{Number: 33, Trunk: "main"}),
		win.open(7, u2, u2Head, "legion/"+u1.Key, &rankWindowStack{Number: 33, Trunk: "main"}))
	l7Head := win.commit(win.base, "L7 adds its file", map[string]string{"l7.txt": "lower\n"})
	r7Head := win.commit(l7Head, "R7 adds its file", map[string]string{"r7.txt": "r7\n"})
	hiddenHead := win.commit(r7Head, "the private lender adds its file", map[string]string{"hidden-mixed.txt": "upper\n"})
	privateMixedPull := win.open(10, hiddenMixed, hiddenHead, "legion/"+r7.Key, &rankWindowStack{Number: 34, Trunk: "main"})
	pulls = append(pulls, win.open(8, l7, l7Head, "main", nil),
		win.open(9, r7, r7Head, "legion/"+l7.Key, &rankWindowStack{Number: 34, Trunk: "main"}), privateMixedPull)
	win.on()
	posted := map[string]time.Time{win.repo: win.completedStackPass(pulls...)}
	release := board.holdWindowLease()
	defer release()
	heldAt := time.Now()
	completed := board.recordedStackPasses(win.repo)
	mixedBefore := map[string][]byte{}
	callers := []struct {
		name       string
		credential func(*http.Request)
	}{
		{"the named-A credential", scoped},
		{"the unscoped person outside H", person},
	}
	for _, caller := range callers {
		hidden, raw := board.across(caller.credential, privateLower.Key)
		if hidden.Unread == nil || hidden.Unread.Code != "RANK_INPUT_MISSING" || hidden.Unread.Reason != "one or more requested issues were not found" ||
			hidden.Order != nil || hidden.StackLending != nil || bytes.Contains(raw, []byte(`"order"`)) || bytes.Contains(raw, []byte(`"stack_lending"`)) {
			p.t.Fatalf("a private lower layer must get only the missing-key unread answer: %s: %s", caller.name, raw)
		}
		_, missing := board.across(caller.credential, "MISSING-999999")
		if !bytes.Equal(board.rankAnswerWithoutTimes(raw, false), board.rankAnswerWithoutTimes(missing, false)) {
			p.t.Fatalf("a private lower layer differs from a missing key apart from read_at: %s: hidden %s; missing %s", caller.name, raw, missing)
		}
		absent, rawAbsent := board.across(caller.credential, onlyPrivate.Key)
		board.sources(caller.name+" cannot read the only lender", absent, rankSourceWant{issue: onlyPrivate})
		board.requireStoredStackLending("all stored lenders are private", absent, posted, completed, heldAt)
		selected, rawSelected := board.across(caller.credential, l6.Key)
		board.sources(caller.name+" keeps L6's dependency explanation separate", selected, rankSourceWant{issue: l6})
		board.requireStoredStackLending("a hidden rank cannot choose the readable lender", selected, posted, completed, heldAt,
			expectedRankStackLending(l6, u2, win.repo, 5, 7, 33))
		mixed, rawMixed := board.across(caller.credential, l7.Key)
		board.sources(caller.name+" keeps L7's dependency explanation separate", mixed, rankSourceWant{issue: l7})
		board.requireStoredStackLending("a hidden candidate must not hide R7's entry", mixed, posted, completed, heldAt,
			expectedRankStackLending(l7, r7, win.repo, 8, 9, 34))
		mixedBefore[caller.name] = board.rankAnswerWithoutTimes(rawMixed, true)
		for _, rawAnswer := range [][]byte{raw, rawAbsent, rawSelected, rawMixed} {
			for _, secret := range []string{h.cfg.Project, privateLower.Key, privateUpper.Key, hiddenRank.Key, hiddenMixed.Key} {
				if bytes.Contains(rawAnswer, []byte(secret)) {
					p.t.Fatalf("hidden stack lending exposes %q to %s: %s", secret, caller.name, rawAnswer)
				}
			}
		}
	}
	for _, tc := range []struct {
		lower, lender           scratchIssue
		lowerPR, upperPR, stack int
	}{
		{privateLower, publicUpper, 1, 2, 31},
		{onlyPrivate, privateUpper, 3, 4, 32},
		{l6, u1, 5, 6, 33},
		{l7, hiddenMixed, 8, 10, 34},
	} {
		answer, _ := board.across(signedInAsThePerson, tc.lower.Key)
		board.sources("the owner reads the stored stack relation", answer, rankSourceWant{issue: tc.lower})
		board.requireStoredStackLending("the owner ranks readable lenders with H's input", answer, posted, completed, heldAt,
			expectedRankStackLending(tc.lower, tc.lender, win.repo, tc.lowerPR, tc.upperPR, tc.stack))
	}
	// Change GitHub's actual stack, then wait for the next real reconcile period just as the
	// single-stack persistence check does. The held evaluator cannot replace lending early.
	privateMixedPull.Stack, privateMixedPull.BaseRef = nil, "main"
	win.github.put(privateMixedPull)
	nextPeriod := time.Now().UTC().Truncate(rankReconcilePeriod).Add(rankReconcilePeriod + time.Second)
	select {
	case <-time.After(time.Until(nextPeriod)):
	case <-p.t.Context().Done():
		p.t.Fatal("the proof ended before the mixed stack's next real reconcile period")
	}
	win.on()
	testwait.WithinPolling(p.t, rankWindowWait, 50*time.Millisecond, "the private lender's actual removal from L7's stack", func() bool {
		var removed bool
		if err := board.pool.QueryRow(p.t.Context(), `select exists (select from pull_request_window_facts
			where repo = $1 and number = 10 and stack_head = $2 and stack_base = 'main' and stack_number is null)`,
			win.repo, privateMixedPull.Head).Scan(&removed); err != nil {
			p.t.Fatal(err)
		}
		return removed
	})
	for _, caller := range callers {
		persisted, _ := board.across(caller.credential, l7.Key)
		board.requireStoredStackLending("L7 keeps the last completed pass until the evaluator runs", persisted, posted, completed, heldAt,
			expectedRankStackLending(l7, r7, win.repo, 8, 9, 34))
	}
	release()
	win.judgeAgain()
	release = board.holdWindowLease()
	defer release()
	heldAt = time.Now()
	completed = board.recordedStackPasses(win.repo)
	for _, caller := range callers {
		after, rawAfter := board.across(caller.credential, l7.Key)
		board.sources(caller.name+" after the private lender left L7's stack", after, rankSourceWant{issue: l7})
		board.requireStoredStackLending("R7's entry survives removal of the hidden candidate", after, posted, completed, heldAt,
			expectedRankStackLending(l7, r7, win.repo, 8, 9, 34))
		if normalized := board.rankAnswerWithoutTimes(rawAfter, true); !bytes.Equal(mixedBefore[caller.name], normalized) {
			p.t.Fatalf("removing a hidden lender changed R7's visible answer apart from read_at and pass_at: before %s, after %s", mixedBefore[caller.name], normalized)
		}
	}
}

// rankAnswerWithoutTimes preserves every answer member except the read clock and, where
// requested, the completion clock of each lending entry. Each clock is checked separately.
func (b *rankBoardRig) rankAnswerWithoutTimes(raw []byte, passTimes bool) []byte {
	b.t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		b.t.Fatal(err)
	}
	delete(members, "read_at")
	if passTimes {
		var lending []map[string]json.RawMessage
		if err := json.Unmarshal(members["stack_lending"], &lending); err != nil {
			b.t.Fatal(err)
		}
		for _, entry := range lending {
			delete(entry, "pass_at")
		}
		encoded, err := json.Marshal(lending)
		if err != nil {
			b.t.Fatal(err)
		}
		members["stack_lending"] = encoded
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		b.t.Fatal(err)
	}
	return encoded
}
