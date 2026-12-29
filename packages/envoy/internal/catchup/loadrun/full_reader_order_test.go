//go:build catchupload

package loadrun

import (
	"cmp"
	"container/heap"
	"sort"
	"time"
)

type fullOldOrder struct {
	left, right *fullOldOrder
	owner       *fullWay
	generation  uint64
	waiting     *fullOldSession
	number      uint64
	next        uint64
	highest     uint64
	first       time.Time
	leastNext   uint64
	most        uint64
	came        time.Time
	unknown     uint64
}

func fullOrderLess(a, b *fullOldOrder) bool {
	return a.number < b.number || a.number == b.number && a.waiting.session < b.waiting.session
}

func fullOrderPriority(n *fullOldOrder) uint64 {
	x := uint64(n.waiting.session) + 0x9e3779b97f4a7c15
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

func (n *fullOldOrder) refresh() {
	n.leastNext, n.most, n.came = n.next, n.highest, n.first
	n.unknown = 0
	if n.waiting.blind {
		n.unknown = n.next
	}
	for _, child := range [2]*fullOldOrder{n.left, n.right} {
		if child != nil {
			n.leastNext = min(n.leastNext, child.leastNext)
			n.most = max(n.most, child.most)
			n.unknown = max(n.unknown, child.unknown)
			if child.came.Before(n.came) {
				n.came = child.came
			}
		}
	}
}

func fullOrderJoin(left, right *fullOldOrder) *fullOldOrder {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	if fullOrderPriority(left) < fullOrderPriority(right) {
		left.right = fullOrderJoin(left.right, right)
		left.refresh()
		return left
	}
	right.left = fullOrderJoin(left, right.left)
	right.refresh()
	return right
}

func fullOrderMove(root, moving *fullOldOrder) *fullOldOrder {
	if moving == nil {
		return root
	}
	left, right := moving.left, moving.right
	moving.left, moving.right = nil, nil
	root = fullOrderPut(root, moving)
	return fullOrderMove(fullOrderMove(root, left), right)
}

func fullOrderPut(root, node *fullOldOrder) *fullOldOrder {
	if root == nil {
		node.refresh()
		return node
	}
	if fullOrderLess(node, root) {
		root.left = fullOrderPut(root.left, node)
		if fullOrderPriority(root.left) < fullOrderPriority(root) {
			next := root.left
			root.left, next.right = next.right, root
			root.refresh()
			root = next
		}
	} else {
		root.right = fullOrderPut(root.right, node)
		if fullOrderPriority(root.right) < fullOrderPriority(root) {
			next := root.right
			root.right, next.left = next.left, root
			root.refresh()
			root = next
		}
	}
	root.refresh()
	return root
}

func fullOrderTake(root, node *fullOldOrder) *fullOldOrder {
	if root == node {
		return fullOrderJoin(root.left, root.right)
	}
	if fullOrderLess(node, root) {
		root.left = fullOrderTake(root.left, node)
	} else {
		root.right = fullOrderTake(root.right, node)
	}
	root.refresh()
	return root
}

func fullOrderFirst(root *fullOldOrder) *fullOldOrder {
	if root == nil {
		return nil
	}
	for root.left != nil {
		root = root.left
	}
	return root
}

func fullOrderPassed(root *fullOldOrder, position uint64) *fullOldSession {
	if root == nil || root.leastNext >= position {
		return nil
	}
	if found := fullOrderPassed(root.left, position); found != nil {
		return found
	}
	if root.next < position {
		return root.waiting
	}
	return fullOrderPassed(root.right, position)
}

func fullOrderThrough(root *fullOldOrder, limit uint64) (highest uint64) {
	if root == nil {
		return 0
	}
	if root.unknown >= limit {
		return limit
	}
	if root.most <= limit {
		return root.most
	}
	if root.number > limit {
		return fullOrderThrough(root.left, limit)
	}
	w := root.waiting
	if w.blind {
		highest = min(limit, w.next())
	}
	if at := sort.Search(len(w.missing), func(i int) bool { return w.missing[i] <= limit }); at < len(w.missing) {
		highest = max(highest, w.missing[at])
	}
	if highest == limit {
		return highest
	}
	highest = max(highest, fullOrderThrough(root.left, limit))
	if highest == limit {
		return highest
	}
	return max(highest, fullOrderThrough(root.right, limit))
}

func (m *fullOldMail) touch(w *fullOldSession) {
	if w.order.owner != nil && w.order.generation <= w.order.owner.generation {
		w.rides = true
	}
}

func (m *fullOldMail) unorder(w *fullOldSession) {
	n := &w.order
	if n.owner == nil {
		return
	}
	root := &n.owner.waiting
	if n.generation <= n.owner.generation {
		root = &n.owner.riding
	}
	*root = fullOrderTake(*root, n)
	n.left, n.right, n.owner = nil, nil, nil
}

func (m *fullOldMail) ordered(now time.Time, w *fullOldSession) {
	if m.sessions[w.session] != w {
		return
	}
	needs := w.needs()
	n, way := &w.order, m.wayOf(w)
	generation := way.generation
	if !w.rides {
		generation++
	}
	if n.owner != nil && (needs == 0 || n.owner != way || n.generation != generation || n.number != needs) {
		m.unorder(w)
	}
	if needs != 0 {
		n.waiting, n.number, n.next, n.highest, n.first = w, needs, w.next(), w.missing[0], w.came
		root := &way.riding
		if !w.rides {
			root = &way.waiting
		}
		if n.owner == nil {
			n.owner, n.generation = way, generation
			*root = fullOrderPut(*root, n)
		} else {
			fullOrderRefresh(*root, n)
		}
	}
	m.schedule(now, w)
}

func fullOrderRefresh(root, node *fullOldOrder) {
	if root != node {
		if fullOrderLess(node, root) {
			fullOrderRefresh(root.left, node)
		} else {
			fullOrderRefresh(root.right, node)
		}
	}
	root.refresh()
}

type fullOldDue struct {
	page bool
	all  []*fullOldSession
}

func (q *fullOldDue) index(w *fullOldSession) *int {
	if q.page {
		return &w.pageIndex
	}
	return &w.dueIndex
}

func (q *fullOldDue) Len() int { return len(q.all) }
func (q *fullOldDue) Less(i, j int) bool {
	a, b := q.all[i], q.all[j]
	if q.page {
		return cmp.Or(a.pageAt.Compare(b.pageAt), cmp.Compare(a.session, b.session)) < 0
	}
	return cmp.Or(a.due.Compare(b.due), cmp.Compare(a.session, b.session)) < 0
}
func (q *fullOldDue) Swap(i, j int) {
	q.all[i], q.all[j] = q.all[j], q.all[i]
	*q.index(q.all[i]), *q.index(q.all[j]) = i, j
}
func (q *fullOldDue) Push(value any) {
	w := value.(*fullOldSession)
	*q.index(w) = len(q.all)
	q.all = append(q.all, w)
}
func (q *fullOldDue) Pop() any {
	last := len(q.all) - 1
	w := q.all[last]
	q.all[last] = nil
	q.all = q.all[:last]
	*q.index(w) = -1
	return w
}
func (q *fullOldDue) remove(w *fullOldSession) {
	if i := *q.index(w); i >= 0 && i < len(q.all) && q.all[i] == w {
		heap.Remove(q, i)
	}
}
func (q *fullOldDue) update(w *fullOldSession) {
	if i := *q.index(w); i >= 0 {
		heap.Fix(q, i)
	} else {
		heap.Push(q, w)
	}
}

func (m *fullOldMail) schedule(now time.Time, w *fullOldSession) {
	due := w.asked.Add(fullOldForgets + time.Nanosecond)
	if len(w.page) != 0 {
		due = fullEarlier(due, w.pageAt.Add(fullOldKeeps+time.Nanosecond))
		m.pages.update(w)
	} else {
		m.pages.remove(w)
	}
	if w.question != nil {
		due = fullEarlier(due, w.asked.Add(fullOldHolds))
		if len(w.ready) != 0 {
			at := fullOrderLater(now.Add(time.Nanosecond), w.ready[0].at.Add(fullOldLeast))
			if len(w.missing) == 0 || len(w.ready) > fullOldPage || w.ready[0].lost {
				at = now.Add(time.Nanosecond)
			}
			due = fullEarlier(due, at)
		}
	}
	w.due = due
	m.due.update(w)
}

func fullEarlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func fullOrderLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
