package pmdoc

const maxMultiblockUnits = 240

func MultiblockRange(doc *Node, r Range) (Range, bool) {
	var blocks []Range
	units := 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if !isTextblock(node.Type) {
			return true
		}
		from, to := pos+1, end-2
		if r.To <= from || r.From >= to {
			return true
		}
		blocks = append(blocks, Range{From: from, To: end - 1})
		units += max(to-from, 0)
		return len(blocks) <= 2
	})
	if len(blocks) != 2 || units > maxMultiblockUnits {
		return Range{}, false
	}
	return Range{From: blocks[0].From, To: blocks[1].To}, true
}
