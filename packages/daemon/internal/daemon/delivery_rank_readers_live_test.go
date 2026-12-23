//go:build e2e

package daemon

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (p *deliveryRankProof) nextIssue(r *rankProject, want ...scratchIssue) {
	p.t.Helper()
	keys := issueKeys(want)
	answer, _ := r.board.across(bearing(r.board.server.token), keys...)
	if answer.Unread != nil || !slices.Equal(answer.keys(), keys) {
		p.t.Fatalf("next-issue's candidates rank %v (unread %+v), want %v", answer.keys(), answer.Unread, keys)
	}
	out, code := (cliShell{t: p.t, dir: p.t.TempDir(), session: scratchSession,
		base: r.board.server.base, token: r.board.server.token}).bun(nil, dispatchCLI(p.root), "next-issue", "--project", r.cfg.Project)
	got := strings.Fields(string(out.stdout))
	if code != 0 || !slices.Equal(got, answer.keys()) {
		p.t.Fatalf("dispatch next-issue --project %s: exit %d, stdout %q, stderr %q; want Dispatch's order %v", r.cfg.Project, code, out.stdout, out.stderr, answer.keys())
	}
	p.note("dispatch next-issue --project %s prints %v, matching Dispatch's answer", r.cfg.Project, got)
}

func (p *deliveryRankProof) readersLevels() {
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	holder := a.putHolder("Occupant until A's slot frees")
	a2 := a.file("A2: P1 at place 20", 1, nil)
	a1 := a.file("A1: P3 at place 10", 3, nil)
	b1 := b.file("B1: P1 at place 30", 1, nil)
	board.order(a1, a2, b1)
	a.todo(a1, a2)
	answer, _ := board.across(signedInAsThePerson, b1.Key, a2.Key, a1.Key)
	board.ordered(answer, []scratchIssue{a1, a2, b1}, nil)
	p.nextIssue(a, a1, a2)
	a.line(a1, a2)
	p.cliLine(a, a1, a2)
	a.free(holder, "backlog")
	a.takesSlot(a1, []scratchIssue{a2})
	p.cliActive(a, a1)

	prB := win.open(1, b1, win.commit(win.base, "B1 edits s", map[string]string{"s.txt": "b1\n"}), "main", nil)
	prA := win.open(2, a1, win.commit(win.base, "A1 edits s", map[string]string{"s.txt": "a1\n"}), "main", nil)
	win.on()
	win.verdicts("B1 held by A1, naming A1, and A1 free", func(v map[int]rankVerdict) bool {
		return v[1].held(2) && v[2].free()
	}, prB, prA)
}

func (p *deliveryRankProof) readersCap() {
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	c2 := b.file("C2: P1 at place 60", 1, nil)
	c1 := a.file("C1: P3 at place 40", 3, nil)
	board.order(c1, c2)
	pr2 := win.open(1, c2, win.commit(win.base, "C2 adds its file", map[string]string{"c2.txt": "c2\n"}), "main", nil)
	pr1 := win.open(2, c1, win.commit(win.base, "C1 adds its file", map[string]string{"c1.txt": "c1\n"}), "main", nil)
	win.on("DISPATCH_MERGE_WINDOW_QUEUE_CAPS=" + rankWindowRepo + "=1")
	win.verdicts("C1 gets the one free queue place and C2 waits for the queue cap", func(v map[int]rankVerdict) bool {
		return v[2].free() && v[1].waitsForCap(1, 1, 0)
	}, pr2, pr1)
}

func (p *deliveryRankProof) readersTie() {
	board, win := p.windowBoard()
	a := board.project("A", 1)
	a.boot()
	holder := a.putHolder("Occupant until the tied prerequisites wait")
	e1 := a.file("E1: P1 at place 80", 1, nil)
	e2 := a.file("E2: P3 at place 70", 3, nil)
	top := a.file("T: place 5, waits on both prerequisites", 2, map[string]any{"blocked_by": []string{e1.Key, e2.Key}})
	board.order(top, e2, e1)
	a.todo(top, e1, e2)
	a.wait("T blocked by E1 and E2, both prerequisites waiting", func(s api.State) bool {
		return slices.Equal(slices.Sorted(slices.Values(blockedBy(s, top.Key))), slices.Sorted(slices.Values([]string{e1.Key, e2.Key}))) &&
			slices.Contains(s.Admission.Waiting, e1.Key) && slices.Contains(s.Admission.Waiting, e2.Key)
	})
	answer, _ := board.across(signedInAsThePerson, e1.Key, e2.Key)
	board.ordered(answer, []scratchIssue{e2, e1}, map[string]string{e1.Key: top.Key, e2.Key: top.Key})
	p.nextIssue(a, e2, e1)
	a.free(holder, "backlog")
	a.takesSlot(e2, []scratchIssue{e1, top})

	pr1 := win.open(1, e1, win.commit(win.base, "E1 edits s", map[string]string{"s.txt": "e1\n"}), "main", nil)
	pr2 := win.open(2, e2, win.commit(win.base, "E2 edits s", map[string]string{"s.txt": "e2\n"}), "main", nil)
	win.on()
	win.verdicts("E1 and E2 both free at T's effective rank, neither held for the other", func(v map[int]rankVerdict) bool {
		return v[1].free() && v[2].free()
	}, pr1, pr2)
}

func (p *deliveryRankProof) readersEdit() {
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	holder := a.putHolder("Occupant that no numeric-level edit can displace")
	a1 := a.file("A1: P3 at place 10", 3, nil)
	a2 := a.file("A2: P1 at place 20", 1, nil)
	b1 := b.file("B1: P1 at place 30", 1, nil)
	c1 := a.file("C1: P3 at place 40", 3, nil)
	c2 := b.file("C2: P1 at place 60", 1, nil)
	e1 := a.file("E1: P1 at place 80", 1, nil)
	e2 := a.file("E2: P3 at place 70", 3, nil)
	top := a.file("T: place 5, waits on E1 and E2", 2, map[string]any{"blocked_by": []string{e1.Key, e2.Key}})
	board.order(top, a1, a2, b1, c1, c2, e2, e1)
	a.todo(top, a1, a2, e1, e2)
	line := []scratchIssue{top, e2, e1, a1, a2}
	lineKeys := issueKeys(line)
	a.line(line...)
	p.cliLine(a, line...)
	p.nextIssue(a, e2, e1, a1, a2)

	pulls := []rankWindowPull{
		win.open(1, a1, win.commit(win.base, "A1 edits s", map[string]string{"s.txt": "a1\n"}), "main", nil),
		win.open(2, b1, win.commit(win.base, "B1 edits s", map[string]string{"s.txt": "b1\n"}), "main", nil),
		win.open(3, c1, win.commit(win.base, "C1 adds its file", map[string]string{"c1.txt": "c1\n"}), "main", nil),
		win.open(4, c2, win.commit(win.base, "C2 adds its file", map[string]string{"c2.txt": "c2\n"}), "main", nil),
		win.open(5, e1, win.commit(win.base, "E1 edits README", map[string]string{"README": "e1\n"}), "main", nil),
		win.open(6, e2, win.commit(win.base, "E2 edits README", map[string]string{"README": "e2\n"}), "main", nil),
	}
	win.on("DISPATCH_MERGE_WINDOW_QUEUE_CAPS=" + rankWindowRepo + "=1")
	baseline := win.verdicts("E2 gets the place, B1 is held by A1, and E1, A1, C1, C2 wait in that order", func(v map[int]rankVerdict) bool {
		return v[6].free() && v[2].held(1) && v[5].waitsForCap(5, 1, 0) &&
			v[1].waitsForCap(1, 1, 1) && v[3].waitsForCap(3, 1, 2) && v[4].waitsForCap(4, 1, 3)
	}, pulls...)
	all := []scratchIssue{top, e2, e1, a1, a2, b1, c1, c2}
	readAcross := func() {
		answer, _ := board.across(signedInAsThePerson, issueKeys(all)...)
		board.ordered(answer, all, map[string]string{e1.Key: top.Key, e2.Key: top.Key})
	}
	readAcross()
	for _, edit := range []struct {
		r     *rankProject
		issue scratchIssue
		level int
	}{
		{a, a1, 1}, {a, a2, 3}, {a, a1, 3}, {a, a2, 1},
		{b, b1, 3}, {a, e1, 3}, {a, c1, 1}, {a, e2, 1},
	} {
		started := time.Now()
		written := edit.r.setLevel(edit.issue, edit.level)
		a.waitWithin(60*time.Second, "the unchanged line after "+written.Key+"'s numeric-level edit", func(s api.State) bool {
			if !rankCurrent(s, lineKeys...) {
				return false
			}
			return !slices.Contains(lineKeys, written.Key) || s.Admission.Rank.ReadAt.After(started)
		})
		win.judgeAgain()
		got := win.verdicts("the same window verdicts after "+written.Key+"'s numeric-level edit", func(v map[int]rankVerdict) bool { return maps.Equal(v, baseline) }, pulls...)
		p.note("after %s=P%d, unchanged window verdicts: %s", written.Key, edit.level, rankVerdictsText(got))
		readAcross()
		p.cliLine(a, line...)
		p.nextIssue(a, e2, e1, a1, a2)
		p.cliActive(a, holder)
		p.cliActive(b)
		for _, issue := range line {
			if status := a.issue(issue.Key).Status; status != "todo" {
				p.t.Fatalf("numeric-level edit starts %s: status %s, want todo", issue.Key, status)
			}
		}
	}
}

func (r *rankProject) setLevel(issue scratchIssue, level int) scratchIssue {
	r.t.Helper()
	if level == 0 {
		r.t.Fatal("a reader edit must not write P0")
	}
	base := r.board.server.base
	written := r.patch(issue.Key, asPerson, map[string]any{"priority": level})
	var read struct {
		Priority *int `json:"priority"`
	}
	dispatchCall(r.t, base, http.MethodGet, "/api/v1/issues/"+written.Key, nil, &read)
	if read.Priority == nil || *read.Priority != level {
		r.t.Fatalf("%s's numeric level after the edit is %v, want P%d", written.Key, read.Priority, level)
	}
	var events []scratchEvent
	dispatchCall(r.t, base, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", written.Key, written.LastSeq-1), nil, &events)
	i := slices.IndexFunc(events, func(e scratchEvent) bool { return e.Seq == written.LastSeq && e.Type == "issue.updated" })
	if i < 0 {
		r.t.Fatalf("no issue.updated event at %s sequence %d: %+v", written.Key, written.LastSeq, events)
	}
	r.applied(fmt.Sprintf("dispatch-%d", events[i].ID))
	return written
}

func (p *deliveryRankProof) readersChain() {
	board := p.board()
	a, b := board.project("A", 1), board.project("B", 2)
	board.boot(a, b)
	a.putHolder("A's holder keeps H and M from starting")
	first := b.putHolder("First occupant of B")
	second := b.file("Second occupant of B", 2, nil)
	b.todo(second)
	b.newWinner(second, first.Key)
	n := b.file("N: last prerequisite at place 95", 2, nil)
	m := a.file("M: middle prerequisite at place 90", 2, map[string]any{"blocked_by": []string{n.Key}})
	h := a.file("H: dependant at place 5", 2, map[string]any{"blocked_by": []string{m.Key}})
	u := b.file("U: unrelated at place 50", 2, nil)
	board.order(h, u, m, n)
	a.todo(h, m)
	b.todo(n, u)
	a.wait("H held by M and M by N of B", func(s api.State) bool {
		return slices.Equal(blockedBy(s, h.Key), []string{m.Key}) && slices.Equal(blockedBy(s, m.Key), []string{n.Key})
	})
	b.line(n, u)
	answer, _ := board.across(signedInAsThePerson, u.Key, n.Key)
	board.ordered(answer, []scratchIssue{n, u}, map[string]string{n.Key: h.Key})
	b.free(first, "backlog")
	b.takesSlot(n, []scratchIssue{u}, second.Key)

	a.patch(m.Key, asPerson, map[string]any{"blocked_by": []string{}})
	answer, _ = board.across(signedInAsThePerson, n.Key, u.Key)
	board.ordered(answer, []scratchIssue{u, n}, nil)
	b.free(second, "backlog")
	b.takesSlot(u, nil, n.Key)

	a.patch(m.Key, asPerson, map[string]any{"blocked_by": []string{n.Key}})
	answer, _ = board.across(signedInAsThePerson, u.Key, n.Key)
	board.ordered(answer, []scratchIssue{n, u}, map[string]string{n.Key: h.Key})
	a.setStatus(m.Key, "done")
	answer, _ = board.across(signedInAsThePerson, n.Key, u.Key)
	board.ordered(answer, []scratchIssue{u, n}, nil)
}

func (p *deliveryRankProof) readersBot() {
	fx := readersBotFixture
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	projects := map[string]*rankProject{"A": a, "B": b}
	byName := map[string]rankBotIssue{}
	filed := map[string]scratchIssue{}
	waitsOn := map[string][]string{}
	numbers := rankBotKeyNumbers(fx)
	for _, issue := range fx.Filed {
		if _, early := filed[issue.WaitedOnBy]; early {
			p.t.Fatalf("the fixture files %s, which %s waits on, after %s", issue.Name, issue.WaitedOnBy, issue.WaitedOnBy)
		}
		var fields map[string]any
		if keys := waitsOn[issue.Name]; len(keys) > 0 {
			fields = map[string]any{"blocked_by": keys}
		}
		byName[issue.Name] = issue
		project := projects[issue.Project]
		filed[issue.Name] = project.file(fmt.Sprintf("%s: P%d at place %d", issue.Name, issue.Level, issue.Place), issue.Level, fields)
		if want := fmt.Sprintf("%s-%d", project.cfg.Project, numbers[issue.Name]); filed[issue.Name].Key != want {
			p.t.Fatalf("Dispatch keyed %s as %s, but rankBotKeyNumbers gives %s", issue.Name, filed[issue.Name].Key, want)
		}
		if issue.WaitedOnBy != "" {
			waitsOn[issue.WaitedOnBy] = append(waitsOn[issue.WaitedOnBy], filed[issue.Name].Key)
		}
	}
	var ranked []scratchIssue
	for _, issue := range slices.SortedFunc(slices.Values(fx.Filed), func(x, y rankBotIssue) int { return x.Place - y.Place }) {
		ranked = append(ranked, filed[issue.Name])
	}
	board.order(ranked...)
	issues := map[int]scratchIssue{}
	inherits := map[string]string{}
	var keys []string
	pullSpecs := make([]rankBotIssue, 0, len(fx.Want))
	for _, issue := range fx.Filed {
		if issue.Pull != 0 {
			pullSpecs = append(pullSpecs, issue)
			issues[issue.Pull] = filed[issue.Name]
			keys = append(keys, filed[issue.Name].Key)
		}
		if issue.WaitedOnBy != "" {
			inherits[filed[issue.Name].Key] = filed[issue.WaitedOnBy].Key
		}
	}
	var want []scratchIssue
	for _, name := range fx.Want {
		want = append(want, filed[name])
	}
	readAcross := func() rankAcross {
		answer, _ := board.across(signedInAsThePerson, keys...)
		board.ordered(answer, want, inherits)
		return answer
	}

	env := environLookup(sharedScratchBroker().withDaemonIdentity(nil))
	getenv := func(name string) string { value, _ := env(name); return value }
	log := quietLogger()
	daemons := make(map[string]*dispatch.HTTPClient, len(projects))
	for projectName, project := range projects {
		cfg := project.cfg
		cfg.DispatchTokenBroker = true
		broker, _, err := tradeBrokerCredential(p.t.Context(), cfg, getenv, log)
		if err != nil {
			p.t.Fatal(err)
		}
		_, client, err := dispatchCredential(p.t.Context(), cfg, "", broker, log)
		if err != nil {
			p.t.Fatal(err)
		}
		daemons[projectName] = client
	}
	var pulls []rankWindowPull
	slices.SortFunc(pullSpecs, func(a, b rankBotIssue) int { return a.Pull - b.Pull })
	for _, spec := range pullSpecs {
		number, issue := spec.Pull, filed[spec.Name]
		head := win.commit(win.base, issue.Key+" adds its file", map[string]string{issue.Key + ".txt": issue.Key + "\n"})
		pulls = append(pulls, win.open(number, issue, head, "main", nil))
		p.recordBotAcceptance(daemons[spec.Project], issue.Key, number, head)
	}
	since := time.Now()
	win.on("DISPATCH_MERGE_BOT_MODES="+rankWindowRepo+"=print", "DISPATCH_MERGE_BOT_GROUP_SIZES="+rankWindowRepo+"=2")
	win.verdicts(fmt.Sprintf("all %d free, as none conflicts with another", len(pulls)), func(v map[int]rankVerdict) bool {
		for number := range issues {
			if !v[number].free() {
				return false
			}
		}
		return true
	}, pulls...)
	board.botFollows(readAcross(), win.botOrder(2, issues, since), issues)

	for _, edit := range fx.Edits {
		issue := byName[edit.Name]
		written := projects[issue.Project].setLevel(filed[edit.Name], edit.Level)
		win.botJudgesAgain()
		p.note("after %s (%s)=P%d:", written.Key, edit.Name, edit.Level)
		board.botFollows(readAcross(), win.botOrder(2, issues, since), issues)
	}
}

// recordBotAcceptance lets rank decide among ready pulls without bypassing the bot's acceptance
// gate, which requires a daemon's pass at a Legion pull request's head.
func (p *deliveryRankProof) recordBotAcceptance(client *dispatch.HTTPClient, issue string, number int, head string) {
	p.t.Helper()
	ctx := p.t.Context()
	const task = "default"
	plan := dispatch.PlanWrite{Generation: 1, Source: "default",
		Tasks: []dispatch.PlanTask{{ID: task, Steps: []string{"implementer", "acceptance:owner"}}}}
	if err := client.PutPlan(ctx, issue, uuid.NewString(), plan); err != nil {
		p.t.Fatalf("record the plan for %s: %v", issue, err)
	}
	now := time.Now().UTC()
	id := uuid.NewString()
	step := dispatch.StepWrite{Task: task, Step: 2, Kind: "step", Role: "acceptance", Type: "review", Generation: 1,
		StartedAt: &now, EndedAt: &now, Result: new("passed"),
		StepPullRequest: &dispatch.StepPullRequest{Repo: rankWindowRepo, Number: number}}
	if err := client.PutStep(ctx, issue, id, step); err != nil {
		p.t.Fatalf("record acceptance of %s pull request #%d: %v", issue, number, err)
	}
	if err := client.PutStepCommits(ctx, issue, id, step, dispatch.StepCommits{EndCommit: head}); err != nil {
		p.t.Fatalf("record the accepted head of %s pull request #%d: %v", issue, number, err)
	}
}

type rankBotGroup struct {
	Mode    string `json:"mode"`
	Size    int    `json:"size"`
	Members []struct {
		Number int `json:"number"`
		Rank   struct {
			Known    bool   `json:"known"`
			IssueKey string `json:"issue_key"`
		} `json:"rank"`
	} `json:"members"`
	LeftOut []struct {
		Number int    `json:"number"`
		Reason string `json:"reason"`
	} `json:"left_out"`
}

func (w *rankWindow) botOrder(size int, issues map[int]scratchIssue, since time.Time) []int {
	w.t.Helper()
	var groups []rankBotGroup
	var order []int
	judged := func() bool {
		groups = nil
		now := time.Now().UTC()
		for day := since.UTC().Truncate(24 * time.Hour); !day.After(now); day = day.AddDate(0, 0, 1) {
			var read struct {
				Groups []rankBotGroup `json:"groups"`
			}
			dispatchCall(w.t, w.board.server.base, http.MethodGet, "/api/v2/merge-bot/groups?repo="+w.repo+"&day="+day.Format(time.DateOnly), nil, &read)
			groups = append(groups, read.Groups...)
		}
		if len(groups) == 0 {
			return false
		}
		group := groups[len(groups)-1]
		if group.Mode != "print" || group.Size != size || len(group.Members) != size {
			return false
		}
		order = order[:0]
		for _, member := range group.Members {
			if issue, ok := issues[member.Number]; !ok || !member.Rank.Known || member.Rank.IssueKey != issue.Key {
				return false
			}
			order = append(order, member.Number)
		}
		for _, left := range group.LeftOut {
			if _, ok := issues[left.Number]; !ok || left.Reason != "beyond_size" {
				return false
			}
			order = append(order, left.Number)
		}
		return slices.Equal(slices.Sorted(slices.Values(order)), slices.Sorted(maps.Keys(issues)))
	}
	if !testwait.Holds(rankWindowWait, 200*time.Millisecond, judged) {
		w.t.Fatalf("waited %s for a group of the merge bot that takes %d of #%v and leaves the others out beyond its size: it recorded %+v",
			rankWindowWait, size, slices.Sorted(maps.Keys(issues)), groups)
	}
	w.board.note("the merge bot's newest group takes %v and leaves %v out beyond its size %d", order[:size], order[size:], size)
	return order
}

func (b *rankBoardRig) botFollows(answer rankAcross, order []int, issues map[int]scratchIssue) {
	b.t.Helper()
	keys := make([]string, len(order))
	shown := make([]string, len(order))
	for i, number := range order {
		keys[i] = issues[number].Key
		shown[i] = fmt.Sprintf("#%d of %s", number, keys[i])
	}
	ranked := answer.keys()
	if slices.Equal(keys, ranked) {
		b.note("the merge bot's order %s is Dispatch's rank across projects %v", strings.Join(shown, ", "), ranked)
		return
	}
	for i, first := range order {
		for _, later := range order[i+1:] {
			x, y := issues[first].Key, issues[later].Key
			if at, above := slices.Index(ranked, x), slices.Index(ranked, y); at >= 0 && above >= 0 && above < at {
				b.t.Fatalf("the merge bot takes #%d of %s before #%d of %s, but Dispatch's rank across projects puts %s above %s: the bot's order is %s, Dispatch's %v",
					first, x, later, y, y, x, strings.Join(shown, ", "), ranked)
			}
		}
	}
	b.t.Fatalf("the merge bot's order %s is not Dispatch's rank across projects %v", strings.Join(shown, ", "), ranked)
}
