package backlog

import (
	"cmp"
	"container/heap"
	"sort"
	"time"
)

type sessionOrder[T Copy] struct {
	left, right *sessionOrder[T]
	owner       *sweep[T]
	generation  uint64
	waiting     *session[T]
	number      uint64
	next        uint64
	highest     uint64
	first       time.Time
	leastNext   uint64
	most        uint64
	came        time.Time
	unknown     uint64
}

func orderLess[T Copy](a, b *sessionOrder[T]) bool {
	return a.number < b.number || a.number == b.number && a.waiting.session < b.waiting.session
}

func orderPriority[T Copy](n *sessionOrder[T]) uint64 {
	x := uint64(n.waiting.session) + 0x9e3779b97f4a7c15
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

func (n *sessionOrder[T]) refresh() {
	n.leastNext, n.most, n.came = n.next, n.highest, n.first
	n.unknown = 0
	if n.waiting.blind {
		n.unknown = n.next
	}
	for _, child := range [2]*sessionOrder[T]{n.left, n.right} {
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

func orderJoin[T Copy](left, right *sessionOrder[T]) *sessionOrder[T] {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	if orderPriority(left) < orderPriority(right) {
		left.right = orderJoin(left.right, right)
		left.refresh()
		return left
	}
	right.left = orderJoin(left, right.left)
	right.refresh()
	return right
}

func orderMove[T Copy](root, moving *sessionOrder[T]) *sessionOrder[T] {
	if moving == nil {
		return root
	}
	left, right := moving.left, moving.right
	moving.left, moving.right = nil, nil
	root = orderPut(root, moving)
	return orderMove(orderMove(root, left), right)
}

func orderPut[T Copy](root, node *sessionOrder[T]) *sessionOrder[T] {
	if root == nil {
		node.refresh()
		return node
	}
	if orderLess(node, root) {
		root.left = orderPut(root.left, node)
		if orderPriority(root.left) < orderPriority(root) {
			next := root.left
			root.left, next.right = next.right, root
			root.refresh()
			root = next
		}
	} else {
		root.right = orderPut(root.right, node)
		if orderPriority(root.right) < orderPriority(root) {
			next := root.right
			root.right, next.left = next.left, root
			root.refresh()
			root = next
		}
	}
	root.refresh()
	return root
}

func orderTake[T Copy](root, node *sessionOrder[T]) *sessionOrder[T] {
	if root == node {
		return orderJoin(root.left, root.right)
	}
	if orderLess(node, root) {
		root.left = orderTake(root.left, node)
	} else {
		root.right = orderTake(root.right, node)
	}
	root.refresh()
	return root
}

func orderFirst[T Copy](root *sessionOrder[T]) *sessionOrder[T] {
	if root == nil {
		return nil
	}
	for root.left != nil {
		root = root.left
	}
	return root
}

func orderPassed[T Copy](root *sessionOrder[T], position uint64) *session[T] {
	if root == nil || root.leastNext >= position {
		return nil
	}
	if found := orderPassed(root.left, position); found != nil {
		return found
	}
	if root.next < position {
		return root.waiting
	}
	return orderPassed(root.right, position)
}

func orderThrough[T Copy](root *sessionOrder[T], limit uint64) (highest uint64) {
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
		return orderThrough(root.left, limit)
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
	highest = max(highest, orderThrough(root.left, limit))
	if highest == limit {
		return highest
	}
	return max(highest, orderThrough(root.right, limit))
}

func (m *Mail[T]) touch(w *session[T]) {
	if w.order.owner != nil && w.order.generation <= w.order.owner.generation {
		w.rides = true
	}
}

func (m *Mail[T]) unorder(w *session[T]) {
	n := &w.order
	if n.owner == nil {
		return
	}
	root := &n.owner.waiting
	if n.generation <= n.owner.generation {
		root = &n.owner.riding
	}
	*root = orderTake(*root, n)
	n.left, n.right, n.owner = nil, nil, nil
}

func (m *Mail[T]) ordered(now time.Time, w *session[T]) {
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
			*root = orderPut(*root, n)
		} else {
			orderRefresh(*root, n)
		}
	}
	m.schedule(now, w)
}

func orderRefresh[T Copy](root, node *sessionOrder[T]) {
	if root != node {
		if orderLess(node, root) {
			orderRefresh(root.left, node)
		} else {
			orderRefresh(root.right, node)
		}
	}
	root.refresh()
}

type sessionDue[T Copy] struct {
	page bool
	all  []*session[T]
}

func (q *sessionDue[T]) index(w *session[T]) *int {
	if q.page {
		return &w.pageIndex
	}
	return &w.dueIndex
}

func (q *sessionDue[T]) Len() int { return len(q.all) }
func (q *sessionDue[T]) Less(i, j int) bool {
	a, b := q.all[i], q.all[j]
	if q.page {
		return cmp.Or(a.pageAt.Compare(b.pageAt), cmp.Compare(a.session, b.session)) < 0
	}
	return cmp.Or(a.due.Compare(b.due), cmp.Compare(a.session, b.session)) < 0
}
func (q *sessionDue[T]) Swap(i, j int) {
	q.all[i], q.all[j] = q.all[j], q.all[i]
	*q.index(q.all[i]), *q.index(q.all[j]) = i, j
}
func (q *sessionDue[T]) Push(value any) {
	w := value.(*session[T])
	*q.index(w) = len(q.all)
	q.all = append(q.all, w)
}
func (q *sessionDue[T]) Pop() any {
	last := len(q.all) - 1
	w := q.all[last]
	q.all[last] = nil
	q.all = q.all[:last]
	*q.index(w) = -1
	return w
}
func (q *sessionDue[T]) remove(w *session[T]) {
	if i := *q.index(w); i >= 0 && i < len(q.all) && q.all[i] == w {
		heap.Remove(q, i)
	}
}
func (q *sessionDue[T]) update(w *session[T]) {
	if i := *q.index(w); i >= 0 {
		heap.Fix(q, i)
	} else {
		heap.Push(q, w)
	}
}

func (m *Mail[T]) schedule(now time.Time, w *session[T]) {
	due := w.asked.Add(SessionKeep + time.Nanosecond)
	if len(w.page) != 0 {
		due = earlier(due, w.pageAt.Add(PageKeep+time.Nanosecond))
		m.pages.update(w)
	} else {
		m.pages.remove(w)
	}
	if w.question != nil {
		due = earlier(due, w.asked.Add(QuestionHold))
		if len(w.ready) != 0 {
			at := later(now.Add(time.Nanosecond), w.ready[0].at.Add(RetryLeast))
			ready := len(w.ready)
			if len(w.missing) != 0 {
				ready--
			}
			if GoesOut(ready, 0, len(w.missing) == 0) || w.ready[0].lost {
				at = now.Add(time.Nanosecond)
			}
			due = earlier(due, at)
		}
	}
	w.due = due
	m.due.update(w)
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
