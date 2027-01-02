//go:build testhooks

package pmdoc

import (
	"maps"
	"strconv"
	"strings"
	"testing"
)

type oracleFallbackChild struct {
	element *Node
	text    []*Node
}

func oracleFallbackChildren(nodes []*Node) []oracleFallbackChild {
	var children []oracleFallbackChild
	for at := 0; at < len(nodes); {
		if nodes[at].Type != "text" {
			children = append(children, oracleFallbackChild{element: nodes[at]})
			at++
			continue
		}
		end := at + 1
		for end < len(nodes) && nodes[end].Type == "text" {
			end++
		}
		children = append(children, oracleFallbackChild{text: nodes[at:end]})
		at = end
	}
	return children
}

func oracleFallbackContainer(kind string) bool {
	switch kind {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	default:
		return false
	}
}

func oracleFallbackCarryFrom(live, next *Node, allowed, reservedLive, reservedNext map[*Node]bool, contexts, forced [][2]*Node) map[*Node]*Node {
	carried := map[*Node]*Node{}
	if live == nil || next == nil {
		return carried
	}
	ref := newAlignRef(live, next, writtenBlockIDs(next))
	usedLive, usedNext := map[*Node]bool{}, map[*Node]bool{}
	reservedIDs := map[string]bool{}
	validID := func(node *Node) string {
		id := node.ID()
		if strings.IndexByte(id, 0) >= 0 {
			return ""
		}
		return id
	}
	for node, reserved := range reservedLive {
		if reserved {
			usedLive[node] = true
			if id := validID(node); id != "" {
				reservedIDs[id] = true
			}
		}
	}
	for node, reserved := range reservedNext {
		if reserved {
			usedNext[node] = true
		}
	}
	for _, node := range ref.nextBlocks {
		if id := validID(node); id != "" {
			reservedIDs[id] = true
		}
	}

	children := map[*Node][]oracleFallbackChild{}
	siblings := func(node *Node) []oracleFallbackChild {
		if result, known := children[node]; known {
			return result
		}
		result := oracleFallbackChildren(node.Children)
		children[node] = result
		return result
	}
	unchanged := map[[2]*Node]bool{}
	same := func(held, uploaded *Node) bool {
		pair := [2]*Node{held, uploaded}
		if result, known := unchanged[pair]; known {
			return result
		}
		result := unchangedNode(uploaded, held)
		unchanged[pair] = result
		return result
	}
	equalChild := func(held, uploaded oracleFallbackChild) bool {
		if held.element != nil || uploaded.element != nil {
			return held.element != nil && uploaded.element != nil && same(held.element, uploaded.element)
		}
		if len(held.text) != len(uploaded.text) {
			return false
		}
		for at := range held.text {
			if !same(held.text[at], uploaded.text[at]) {
				return false
			}
		}
		return true
	}
	common := func(held, uploaded []oracleFallbackChild) (left, right int) {
		limit := min(len(held), len(uploaded))
		for left < limit && equalChild(held[left], uploaded[left]) {
			left++
		}
		for left+right < limit && equalChild(held[len(held)-right-1], uploaded[len(uploaded)-right-1]) {
			right++
		}
		return left, right
	}
	factors := map[[2]*Node]int{}
	factor := func(held, uploaded *Node) int {
		pair := [2]*Node{held, uploaded}
		if result, known := factors[pair]; known {
			return result
		}
		left, right := common(siblings(held), siblings(uploaded))
		factors[pair] = left + right
		return left + right
	}
	kind := func(held, uploaded oracleFallbackChild) bool {
		if held.element == nil || uploaded.element == nil {
			return held.element == nil && uploaded.element == nil
		}
		return held.element.Type == uploaded.element.Type
	}
	candidate := map[*Node]*Node{}
	assign := func(held, uploaded *Node) {
		if !allowed[held] || usedLive[held] || usedNext[uploaded] || held.Type == "doc" || isInlineNodeType(held.Type) {
			return
		}
		id := validID(held)
		if id == "" || validID(uploaded) != "" || reservedIDs[id] {
			return
		}
		if !ref.sameClass(held, uploaded) && !readingIDSameContainer(held, uploaded) {
			return
		}
		candidate[held] = uploaded
		usedLive[held], usedNext[uploaded] = true, true
	}
	var whole func(held, uploaded *Node)
	whole = func(held, uploaded *Node) {
		assign(held, uploaded)
		for at := range held.Children {
			whole(held.Children[at], uploaded.Children[at])
		}
	}
	var read func(held, uploaded *Node)
	keep := func(held, uploaded *Node) {
		if same(held, uploaded) {
			whole(held, uploaded)
			return
		}
		if IsTypedBlock(uploaded.Type) {
			if id := validID(uploaded); id == "" || id != validID(held) {
				return
			}
		} else if oracleFallbackContainer(uploaded.Type) {
			assign(held, uploaded)
		}
		read(held, uploaded)
	}
	read = func(held, uploaded *Node) {
		xs, ys := siblings(held), siblings(uploaded)
		left, right := common(xs, ys)
		for at := range left {
			if xs[at].element != nil {
				keep(xs[at].element, ys[at].element)
			}
		}
		for at := 1; at <= right; at++ {
			x, y := xs[len(xs)-at], ys[len(ys)-at]
			if x.element != nil {
				keep(x.element, y.element)
			}
		}
		for left+right < len(xs) && left+right < len(ys) {
			lx, ly := xs[left], ys[left]
			rx, ry := xs[len(xs)-right-1], ys[len(ys)-right-1]
			if lx.element == nil && ly.element == nil {
				left++
				continue
			}
			leftMatches := lx.element != nil && kind(lx, ly)
			rightMatches := rx.element != nil && kind(rx, ry)
			if leftMatches && rightMatches {
				if factor(lx.element, ly.element) < factor(rx.element, ry.element) {
					leftMatches = false
				} else {
					rightMatches = false
				}
			}
			switch {
			case leftMatches:
				keep(lx.element, ly.element)
				left++
			case rightMatches:
				keep(rx.element, ry.element)
				right++
			default:
				run := 1
				for left+run < len(xs)-right && left+run < len(ys)-right && !kind(xs[left+run], ys[left+run]) {
					run++
				}
				left += run
			}
		}
	}
	read(live, next)
	for _, context := range contexts {
		read(context[0], context[1])
	}
	gapPair := map[*Node]*Node{}
	runPair := func(held, uploaded *Node) {
		whole(held, uploaded)
		if len(blockChildren(held)) == 0 && len(blockChildren(uploaded)) == 0 && ref.sameClass(held, uploaded) {
			gapPair[held] = uploaded
		}
	}
	partner, partnered := map[*Node]*Node{}, map[*Node]bool{}
	for _, pair := range forced {
		partner[pair[0]], partnered[pair[1]] = pair[1], true
	}
	parentOf := func(node *Node) *Node {
		if parent := ref.parent[node]; parent != nil {
			return parent
		}
		return next
	}
	gaps := func(held *Node) {
		children := blockChildren(held)
		previous := -1
		for at, child := range children {
			if partner[child] == nil {
				continue
			}
			from := previous
			previous = at
			if from < 0 {
				continue
			}
			start, end := partner[children[from]], partner[child]
			uploaded := parentOf(start)
			if parentOf(end) != uploaded || ref.index[start] >= ref.index[end] {
				continue
			}
			siblings := blockChildren(uploaded)
			between := false
			for _, other := range siblings[ref.index[start]+1 : ref.index[end]] {
				between = between || partnered[other]
			}
			if between {
				continue
			}
			xs, ys := children[from+1:at], siblings[ref.index[start]+1:ref.index[end]]
			limit, left := min(len(xs), len(ys)), 0
			for ; left < limit && same(xs[left], ys[left]); left++ {
				runPair(xs[left], ys[left])
			}
			for right := 0; left+right < limit && same(xs[len(xs)-right-1], ys[len(ys)-right-1]); right++ {
				runPair(xs[len(xs)-right-1], ys[len(ys)-right-1])
			}
		}
	}
	gaps(live)
	for _, held := range ref.liveBlocks {
		gaps(held)
	}
	holder := map[*Node]*Node{}
	for held, uploaded := range candidate {
		holder[uploaded] = held
	}
	for _, start := range ref.liveBlocks {
		if gapPair[start] == nil || !allowed[start] || usedLive[start] {
			continue
		}
		var chain [][2]*Node
		for held := start; held != nil && len(chain) <= len(gapPair); {
			uploaded := gapPair[held]
			id := validID(held)
			if uploaded == nil || candidate[held] == uploaded || !allowed[held] || id == "" || validID(uploaded) != "" || reservedIDs[id] {
				break
			}
			chain = append(chain, [2]*Node{held, uploaded})
			if !usedNext[uploaded] {
				for _, link := range chain {
					candidate[link[0]], holder[link[1]] = link[1], link[0]
					usedLive[link[0]], usedNext[link[1]] = true, true
				}
				break
			}
			held = holder[uploaded]
		}
	}

	from := map[*Node]*Node{}
	for held, uploaded := range candidate {
		from[uploaded] = held
	}
	given := maps.Clone(reservedIDs)
	for _, uploaded := range ref.nextBlocks {
		held := from[uploaded]
		if held == nil || given[validID(held)] {
			continue
		}
		carried[held] = uploaded
		given[validID(held)] = true
	}
	return carried
}

type oracleFallbackFixture struct {
	name, live, upload string
	allowed            []string
	reservedLive       []string
	reservedNext       []string
	contexts, forced   [][2]string
	decorate           func(live, next map[string]*Node)
	want, fixed        map[string]string
	production         bool
}

func TestFallbackOracleOriginalContextFixtures(t *testing.T) {
	t.Parallel()
	for _, test := range []oracleFallbackFixture{
		{
			name: "unchanged subtree descends through a protected parent",
			live: "> x\n", upload: "> x\n",
			reservedLive: []string{"0"}, reservedNext: []string{"0"},
			want: map[string]string{"0/0": "0/0"},
		},
		{
			name: "changed untyped parent descends when its assignment is protected",
			live: "> x\n>\n> old\n", upload: "> x\n>\n> new\n",
			reservedLive: []string{"0"}, reservedNext: []string{"0"},
			want: map[string]string{"0/0": "0/0"},
		},
		{
			name: "unowned parent still reaches its fallback owned child",
			live: "> x\n>\n> old\n", upload: "> x\n>\n> new\n",
			allowed: []string{"0/0"}, want: map[string]string{"0/0": "0/0"},
		},
		{
			name: "changed outside parent attribute blocks assignment not descent",
			live: "> x\n>\n> old\n", upload: "> x\n>\n> new\n",
			decorate: func(live, next map[string]*Node) {
				live["0"].Attrs.carried = carriedAttrs{"outside": "held"}
			},
			want: map[string]string{"0/0": "0/0"}, production: true,
		},
		{
			name: "reserved source is not removed from the sibling list",
			live: "x\n\nx\n\nx\n", upload: "x\n\nx\n",
			reservedLive: []string{"0"}, want: map[string]string{"1": "1"},
		},
		{
			name: "reserved target is not removed from the sibling list",
			live: "x\n\nx\n\nx\n", upload: "x\n\nx\n\nx\n",
			reservedNext: []string{"1"}, want: map[string]string{"0": "0", "2": "2"},
		},
		{
			name: "recursive fallback keeps a repeated occurrence outside the strict best reading",
			live: "A\n\nS\n\nS\n", upload: "S\n\nS\n\nA\n",
			reservedLive: []string{"0"}, reservedNext: []string{"2"},
			want: map[string]string{"1": "1"}, fixed: map[string]string{"0": "2"}, production: true,
		},
		{
			name: "nonoverlapping common prefix and suffix carry repeated leaves",
			live: "x\n\nx\n\nold\n\nx\n\nx\n", upload: "x\n\nx\n\nnew\n\nx\n\nx\n",
			want: map[string]string{"0": "0", "1": "1", "3": "3", "4": "4"}, production: true,
		},
		{
			name: "equal child factors choose the left occurrence",
			live: "> a\n\n---\n\n> b\n", upload: "> c\n",
			want: map[string]string{"0": "0"}, production: true,
		},
		{
			name: "larger right factor wins even when its equal child is reserved",
			live: "> a\n\n---\n\n> x\n>\n> old\n", upload: "> x\n>\n> new\n",
			reservedLive: []string{"2/0"}, reservedNext: []string{"0/0"},
			want: map[string]string{"2": "0"}, fixed: map[string]string{"2/0": "0/0"}, production: true,
		},
		{
			name: "larger left factor keeps the first container",
			live: "> x\n>\n> old\n\n---\n\n> a\n", upload: "> x\n>\n> new\n",
			want: map[string]string{"0": "0", "0/0": "0/0"}, production: true,
		},
		{
			name: "inline text equality contributes to an end factor",
			live: "a\n\nb **bold** tail\n", upload: "c\n\na\n\nb **bold** tail\n",
			decorate: func(live, next map[string]*Node) {
				next["2"].Attrs.carried = carriedAttrs{"outside": "changed"}
			},
			want: map[string]string{"0": "1"},
		},
		{
			name: "a marked text run counts once rather than once per text node",
			live: "lead  \nold\n\nb **bold** tail\n", upload: "lead  \nnew\n\nlead  \nold\n\nb **bold** tail\n",
			decorate: func(live, next map[string]*Node) {
				next["2"].Attrs.carried = carriedAttrs{"outside": "changed"}
			},
			want: map[string]string{},
		},
		{
			name: "changed typed parent naming its live id descends despite reservations",
			live: ":::callout{#held}\nx\n\nx\n\nold\n:::\n", upload: ":::callout{#held}\nx\n\nx\n\nnew\n:::\n",
			reservedLive: []string{"0"}, reservedNext: []string{"0"},
			want: map[string]string{"0/0": "0/0", "0/1": "0/1"}, fixed: map[string]string{"0": "0"}, production: true,
		},
		{
			name: "changed unnamed typed parent stops descent",
			live: ":::callout{#held}\nx\n\nx\n\nold\n:::\n", upload: ":::callout{}\nx\n\nx\n\nnew\n:::\n",
			want: map[string]string{}, production: true,
		},
		{
			name: "changed typed parent naming another id stops descent",
			live: ":::callout{#held}\nx\n\nx\n\nold\n:::\n", upload: ":::callout{#other}\nx\n\nx\n\nnew\n:::\n",
			want: map[string]string{}, production: true,
		},
		{
			name: "unique whole content reserves both endpoints before positional carry",
			live: "x\n\nx\n", upload: "x\n\nx\n",
			decorate: func(live, next map[string]*Node) {
				live["0"].Attrs.carried = carriedAttrs{"outside": "first"}
				next["1"].Attrs.carried = carriedAttrs{"outside": "first"}
			},
			reservedLive: []string{"0", "1"}, reservedNext: []string{"0", "1"},
			want: map[string]string{}, fixed: map[string]string{"0": "1", "1": "0"}, production: true,
		},
		{
			name: "outside leaf attribute changes whole content",
			live: "x\n\nx\n", upload: "x\n\nx\n",
			decorate: func(live, next map[string]*Node) {
				live["0"].Attrs.carried = carriedAttrs{"outside": "held"}
			},
			want: map[string]string{"1": "1"},
		},
		{
			name: "written id anywhere prevents a fallback assignment",
			live: "x\n\nx\n", upload: "x\n\n:::callout{}\nnew\n:::\n",
			decorate: func(live, next map[string]*Node) {
				next["1"].SetID(live["0"].ID())
			},
			want: map[string]string{}, fixed: map[string]string{"0": "1"}, production: true,
		},
		{
			name: "duplicate live ids keep the first uploaded occurrence not the first visited suffix",
			live: "old\n\nx\n\nx\n", upload: "new\n\nx\n\nx\n",
			decorate: func(live, next map[string]*Node) {
				live["1"].SetID("duplicate")
				live["2"].SetID("duplicate")
			},
			want: map[string]string{"1": "1"}, production: true,
		},
		{
			name: "a reserved occurrence also reserves its duplicated live id",
			live: "old\n\nx\n\nx\n", upload: "new\n\nx\n\nx\n",
			decorate: func(live, next map[string]*Node) {
				live["1"].SetID("duplicate")
				live["2"].SetID("duplicate")
			},
			reservedLive: []string{"2"}, want: map[string]string{},
		},
		{
			name: "repeated paragraphs between unique ones that keep their order keep their ids when neither end of the list is common",
			live: "A\n\nR\n\nB\n\nR\n\nC\n", upload: "N\n\nA\n\nR\n\nB\n\nR\n\nC\n\nM\n",
			reservedLive: []string{"0", "2", "4"}, reservedNext: []string{"1", "3", "5"},
			forced: [][2]string{{"0", "1"}, {"2", "3"}, {"4", "5"}},
			want:   map[string]string{"1": "2", "3": "4"}, fixed: map[string]string{"0": "1", "2": "3", "4": "5"}, production: true,
		},
		{
			name: "the gap carry runs after the base traversal and only adds to it",
			live: "S\n\nT\n\nE\n\nD\n\nT\n\nC\n", upload: "C\n\nT\n\nD\n\nS\n\nT\n\nT\n\nE\n",
			reservedLive: []string{"0", "2", "3", "5"}, reservedNext: []string{"3", "6", "2", "0"},
			forced: [][2]string{{"0", "3"}, {"2", "6"}, {"3", "2"}, {"5", "0"}},
			want:   map[string]string{"1": "1", "4": "4"}, fixed: map[string]string{"0": "3", "2": "6", "3": "2", "5": "0"}, production: true,
		},
		{
			name: "a repeated paragraph's carry moves to its gap pair so that another copy keeps its id too",
			live: "S\n\nX\n\nP\n\nX\n\nQ\n", upload: "N\n\nM\n\nS\n\nX\n\nP\n\nX\n\nQ\n\nZ\n",
			reservedLive: []string{"0", "2", "4"}, reservedNext: []string{"2", "4", "6"},
			forced: [][2]string{{"0", "2"}, {"2", "4"}, {"4", "6"}},
			want:   map[string]string{"1": "3", "3": "5"}, fixed: map[string]string{"0": "2", "2": "4", "4": "6"}, production: true,
		},
		{
			name: "repeated lists between unique paragraphs that keep their order keep the ids of their whole subtrees",
			live: "A\n\n- R\n\nB\n\n- R\n\nC\n", upload: "N\n\nA\n\n- R\n\nB\n\n- R\n\nC\n\nM\n",
			reservedLive: []string{"0", "2", "4"}, reservedNext: []string{"1", "3", "5"},
			forced: [][2]string{{"0", "1"}, {"2", "3"}, {"4", "5"}},
			want:   map[string]string{"1": "2", "1/0": "2/0", "1/0/0": "2/0/0", "3": "4", "3/0": "4/0", "3/0/0": "4/0/0"},
			fixed:  map[string]string{"0": "1", "2": "3", "4": "5"}, production: true,
		},
		{
			name: "independently matched moved parent adds its original child context",
			live: "> x\n>\n> x\n>\n> old\n\nLast.\n", upload: "Last.\n\n> x\n>\n> x\n>\n> new\n",
			reservedLive: []string{"0", "1"}, reservedNext: []string{"0", "1"},
			contexts: [][2]string{{"0", "1"}}, want: map[string]string{"0/0": "1/0", "0/1": "1/1"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			live, err := parseUnstamped(test.live, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse live fixture: %v", err)
			}
			next, err := parseUnstamped(test.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse uploaded fixture: %v", err)
			}
			liveAt, nextAt := oracleFallbackAt(live), oracleFallbackAt(next)
			for path, node := range liveAt {
				if node.ID() == "" {
					node.SetID("fallback-live-" + path)
				}
			}
			if test.decorate != nil {
				test.decorate(liveAt, nextAt)
			}
			allowed := map[*Node]bool{}
			if test.allowed == nil {
				for _, node := range liveAt {
					allowed[node] = true
				}
			} else {
				allowed = oracleFallbackSet(t, liveAt, test.allowed)
			}
			reservedLive := oracleFallbackSet(t, liveAt, test.reservedLive)
			reservedNext := oracleFallbackSet(t, nextAt, test.reservedNext)
			nodes := func(pairs [][2]string) [][2]*Node {
				var found [][2]*Node
				for _, paths := range pairs {
					x, y := liveAt[paths[0]], nextAt[paths[1]]
					if x == nil || y == nil {
						t.Fatalf("pair %v is absent from the fixture", paths)
					}
					found = append(found, [2]*Node{x, y})
				}
				return found
			}
			beforeLive, beforeNext := cloneNode(live), cloneNode(next)
			pairs := oracleFallbackCarryFrom(live, next, allowed, reservedLive, reservedNext, nodes(test.contexts), nodes(test.forced))
			got := oracleFallbackPaths(t, live, next, pairs)
			if !maps.Equal(got, test.want) {
				t.Fatalf("fallback carries %s, want %s", standInPaths(got), standInPaths(test.want))
			}
			if !live.EqualWithBlockIDs(beforeLive) || !next.EqualWithBlockIDs(beforeNext) {
				t.Fatal("the oracle changed its original trees")
			}
			if test.production {
				oracleFallbackProduction(t, live, next, test.want, test.fixed)
			}
		})
	}
}

func oracleFallbackAt(root *Node) map[string]*Node {
	at := map[string]*Node{}
	for node, path := range blockPaths(root) {
		at[path] = node
	}
	return at
}

func oracleFallbackSet(t *testing.T, at map[string]*Node, paths []string) map[*Node]bool {
	t.Helper()
	set := map[*Node]bool{}
	for _, path := range paths {
		if at[path] == nil {
			t.Fatalf("fixture has no block at %s", path)
		}
		set[at[path]] = true
	}
	return set
}

func oracleFallbackPaths(t *testing.T, live, next *Node, pairs map[*Node]*Node) map[string]string {
	t.Helper()
	livePaths, nextPaths := blockPaths(live), blockPaths(next)
	paths, ids, targets := map[string]string{}, map[string]bool{}, map[*Node]bool{}
	for held, uploaded := range pairs {
		from, knownLive := livePaths[held]
		to, knownNext := nextPaths[uploaded]
		if !knownLive || !knownNext {
			t.Fatal("fallback carry names a node outside the original trees")
		}
		if ids[held.ID()] || targets[uploaded] {
			t.Fatalf("fallback carry reuses id %q or uploaded target %s", held.ID(), to)
		}
		ids[held.ID()], targets[uploaded] = true, true
		paths[from] = to
	}
	return paths
}

func oracleFallbackProduction(t *testing.T, live, next *Node, fallback, fixed map[string]string) {
	t.Helper()
	liveAt, nextAt := oracleFallbackAt(live), oracleFallbackAt(next)
	want, liveIDs := map[string]string{}, map[string]bool{}
	for _, node := range liveAt {
		liveIDs[node.ID()] = true
	}
	for _, expected := range []map[string]string{fixed, fallback} {
		for from, to := range expected {
			if liveAt[from] == nil || nextAt[to] == nil {
				t.Fatalf("literal carry %s=%s is outside the fixture", from, to)
			}
			if _, twice := want[to]; twice {
				t.Fatalf("literal carries reuse uploaded target %s", to)
			}
			want[to] = liveAt[from].ID()
		}
	}
	written := writtenBlockIDs(next)
	_, err := carryBlockIDsWithin(next, live, written, 0)
	if err != nil {
		t.Fatal(err)
	}
	minted := 0
	ensureBlockIDs(next, func() string {
		minted++
		return "fallback-fresh-" + strconv.Itoa(minted)
	})
	got, seen := map[string]string{}, map[string]bool{}
	for path, node := range nextAt {
		if seen[node.ID()] {
			t.Fatalf("uploaded id %q occurs more than once", node.ID())
		}
		seen[node.ID()] = true
		if liveIDs[node.ID()] {
			got[path] = node.ID()
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("budget-0 uploaded path=id map %v, want %v", got, want)
	}
	for path, id := range written {
		if nextAt[path].ID() != id {
			t.Errorf("written id %q at %s became %q", id, path, nextAt[path].ID())
		}
	}
}
