package pmdoc

// exchangeOrderedMarks is the most marks orderByRank reorders with the exchange sort itself. Its
// comparisons grow with the square of the marks, but it allocates nothing, where rankExchanges
// allocates a heap for each rank on every call; a text is rarely under more marks than this.
const exchangeOrderedMarks = 16

// orderByRank puts marks in writing order by renderMarkRank as an exchange sort does: for each
// position in turn, every later mark of a lower rank than the one standing there swaps into it.
// That sort is not stable, and the order it leaves ties in is the order every build has written
// them in, so a list of any length keeps exactly its exchanges.
func orderByRank(marks []Mark) {
	if len(marks) > exchangeOrderedMarks {
		rankExchanges(marks)
		return
	}
	for i := range marks {
		for j := i + 1; j < len(marks); j++ {
			if renderMarkRank(marks[j].Type) < renderMarkRank(marks[i].Type) {
				marks[i], marks[j] = marks[j], marks[i]
			}
		}
	}
}

// rankExchanges makes orderByRank's exchanges in time linear-logarithmic in the marks. At position
// i the exchange sort swaps in, in turn, each later mark whose rank is below the rank standing at i
// then, and leaves the mark it displaced where the lower one stood: so the next swap's mark is the
// first after i of any rank below the standing one, every mark between keeps its place, and no
// mark before that swap's position can be the one after it. A heap of the positions after i that
// hold each rank finds that mark, and a swap moves the displaced mark's position to its rank's
// heap. A position at or before i is read no more, so a heap drops it when it comes to the top.
func rankExchanges(marks []Mark) {
	var positions [markRanks]positionHeap
	for position, mark := range marks {
		rank := renderMarkRank(mark.Type)
		positions[rank] = append(positions[rank], position)
	}
	for i := range marks {
		standing := renderMarkRank(marks[i].Type)
		for {
			next, nextRank := len(marks), -1
			for rank := range standing {
				heap := &positions[rank]
				for len(*heap) > 0 && (*heap)[0] <= i {
					heap.pop()
				}
				if len(*heap) > 0 && (*heap)[0] < next {
					next, nextRank = (*heap)[0], rank
				}
			}
			if nextRank < 0 {
				break
			}
			positions[nextRank].pop()
			positions[standing].push(next)
			marks[i], marks[next] = marks[next], marks[i]
			standing = nextRank
		}
	}
}

// positionHeap is a min-heap of mark positions. Positions appended in ascending order are one.
type positionHeap []int

func (h *positionHeap) push(position int) {
	*h = append(*h, position)
	heap := *h
	for child := len(heap) - 1; child > 0; {
		parent := (child - 1) / 2
		if heap[parent] <= heap[child] {
			return
		}
		heap[parent], heap[child] = heap[child], heap[parent]
		child = parent
	}
}

func (h *positionHeap) pop() {
	heap := *h
	last := len(heap) - 1
	heap[0] = heap[last]
	heap = heap[:last]
	for parent := 0; ; {
		child := 2*parent + 1
		if child >= len(heap) {
			break
		}
		if child+1 < len(heap) && heap[child+1] < heap[child] {
			child++
		}
		if heap[parent] <= heap[child] {
			break
		}
		heap[parent], heap[child] = heap[child], heap[parent]
		parent = child
	}
	*h = heap
}
