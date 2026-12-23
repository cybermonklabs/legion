//go:build e2e

package daemon

import (
	"fmt"
	"strings"
)

func (p *deliveryRankProof) oneOrderWindow() {
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	w1 := a.file("W1: first priority, lower place", 1, nil)
	w2 := b.file("W2: third priority, higher place", 3, nil)
	board.order(w2, w1)
	pr1 := win.open(1, w1, win.commit(win.base, "W1 edits s", map[string]string{"s.txt": "w1\n"}), "main", nil)
	pr2 := win.open(2, w2, win.commit(win.base, "W2 edits s", map[string]string{"s.txt": "w2\n"}), "main", nil)
	win.on()
	win.verdicts("W1 held by W2, and W2 not held by W1", func(v map[int]rankVerdict) bool { return v[1].held(2) && v[2].free() }, pr1, pr2)
}

func (p *deliveryRankProof) ownPlaceWindow() {
	board, win := p.windowBoard()
	r := board.project("A", 1)
	r.boot()
	root := r.file("Root of C2 at place 10", 2, nil)
	c2 := r.file("C2: child at place 90", 2, map[string]any{"parent": root.Key})
	u := r.file("U: unrelated at place 50", 2, nil)
	r.before(u.Key, c2.Key)
	board.places(root, u, c2)
	prC2 := win.open(1, c2, win.commit(win.base, "C2 edits s", map[string]string{"s.txt": "c2\n"}), "main", nil)
	prU := win.open(2, u, win.commit(win.base, "U edits s", map[string]string{"s.txt": "u\n"}), "main", nil)
	win.on()
	win.verdicts("C2 held by U, and U not held by C2", func(v map[int]rankVerdict) bool { return v[1].held(2) && v[2].free() }, prC2, prU)
}

func (p *deliveryRankProof) dependenciesWindow() {
	board, win := p.windowBoard()
	r := board.project("A", 1)
	r.boot()
	d := r.file("D: dependent at place 10", 2, nil)
	l := r.file("L: prerequisite at place 90", 2, nil)
	k := r.file("K: unrelated at place 50", 2, nil)
	r.before(k.Key, l.Key)
	r.patch(d.Key, asPerson, map[string]any{"blocked_by": []string{l.Key}})
	board.note("%s is blocked by %s", d.Key, l.Key)
	board.places(d, k, l)
	prL := win.open(1, l, win.commit(win.base, "L edits s", map[string]string{"s.txt": "l\n"}), "main", nil)
	prK := win.open(2, k, win.commit(win.base, "K edits s", map[string]string{"s.txt": "k\n"}), "main", nil)
	win.on()
	win.verdicts("K held by L, and L not held by K", func(v map[int]rankVerdict) bool { return v[2].held(1) && v[1].free() }, prL, prK)
}

func (p *deliveryRankProof) dependenciesStack() {
	board, win := p.windowBoard()
	r := board.project("A", 1)
	r.boot()
	v := r.file("V: upper layer at place 10", 2, nil)
	k3 := r.file("K3: at place 50", 2, nil)
	l3 := r.file("L3: lower layer at place 90", 2, nil)
	board.places(v, k3, l3)
	lower := win.commit(win.base, "L3 edits s", map[string]string{"s.txt": "l3\n"})
	upper := win.commit(lower, "V adds a file", map[string]string{"v.txt": "v\n"})
	prL3 := win.open(1, l3, lower, "main", nil)
	prV := win.open(2, v, upper, "legion/"+l3.Key, &rankWindowStack{Number: 1, Trunk: "main"})
	prK3 := win.open(3, k3, win.commit(win.base, "K3 edits s", map[string]string{"s.txt": "k3\n"}), "main", nil)
	win.on()
	win.verdicts("L3 alone free, and K3 held by the stack", func(v map[int]rankVerdict) bool { return v[1].free() && v[3].held(1, 2) }, prL3, prV, prK3)
}

func (p *deliveryRankProof) dependenciesDependant() {
	board, win := p.windowBoard()
	r := board.project("A", 1)
	r.boot()
	y := r.file("Y: dependant at place 10", 2, nil)
	x := r.file("X: prerequisite at place 90", 2, nil)
	r.patch(y.Key, asPerson, map[string]any{"blocked_by": []string{x.Key}})
	board.note("%s is blocked by %s", y.Key, x.Key)
	board.places(y, x)
	prX := win.open(1, x, win.commit(win.base, "X edits s", map[string]string{"s.txt": "x\n"}), "main", nil)
	prY := win.open(2, y, win.commit(win.base, "Y edits s", map[string]string{"s.txt": "y\n"}), "main", nil)
	win.on()
	win.verdicts("X and Y both free, neither held for the other", func(v map[int]rankVerdict) bool { return v[1].free() && v[2].free() }, prX, prY)
}

func (p *deliveryRankProof) unreadWindow() {
	board, win := p.windowBoard()
	a, b := board.project("A", 1), board.project("B", 1)
	board.boot(a, b)
	w3 := a.file("W3: lower place", 2, nil)
	w4 := b.file("W4: higher place", 2, nil)
	y := b.file("Y: the issue the fixture's cycle runs through", 2, nil)
	board.order(w4, w3)
	h3 := win.commit(win.base, "W3 edits s", map[string]string{"s.txt": "w3\n"})
	pr3 := win.open(1, w3, h3, "main", nil)
	pr4 := win.open(2, w4, win.commit(win.base, "W4 edits s", map[string]string{"s.txt": "w4\n"}), "main", nil)
	win.on()
	win.verdicts("W3 held by W4", func(v map[int]rankVerdict) bool { return v[1].held(2) && v[2].free() }, pr3, pr4)
	before := len(win.github.created(h3))
	noSuccess := func() {
		p.t.Helper()
		for _, run := range win.github.created(h3)[before:] {
			if run.Conclusion == "success" {
				p.t.Fatalf("W3 gets a new success while W4's rank is unreadable: %q", run.Title)
			}
		}
	}
	link := func(statement, what string) {
		p.t.Helper()
		if _, err := board.pool.Exec(p.t.Context(), statement, w4.Key, y.Key); err != nil {
			p.t.Fatalf("%s: %v", what, err)
		}
		if _, err := board.pool.Exec(p.t.Context(), `select pg_notify('dispatch_merge_window', '')`); err != nil {
			p.t.Fatal(err)
		}
		board.note("%s in the isolated database, and woke the window's evaluator", what)
	}
	link(`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2), ($2, 'blocked_by', $1)`,
		"made "+w4.Key+" and "+y.Key+" block each other")
	unread := fmt.Sprintf("Not judged: the delivery rank of the Dispatch issue of #%d", pr4.Number)
	win.verdicts("W3 not judged, naming W4's rank", func(v map[int]rankVerdict) bool {
		noSuccess()
		if strings.Contains(v[1].Title, w4.Key) {
			p.t.Fatalf("W3's run %s names W4's key %s", v[1], w4.Key)
		}
		return v[1].Posted && v[1].Conclusion != "success" && strings.HasPrefix(v[1].Title, unread)
	}, pr3, pr4)
	link(`delete from issue_links where kind = 'blocked_by' and (issue_key, target_key) in (($1, $2), ($2, $1))`,
		"took the cycle of "+w4.Key+" and "+y.Key+" away")
	win.verdicts("W3 held by W4 again", func(v map[int]rankVerdict) bool { noSuccess(); return v[1].held(2) }, pr3, pr4)
	noSuccess()
}
