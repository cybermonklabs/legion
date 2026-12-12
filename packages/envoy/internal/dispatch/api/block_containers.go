package api

import (
	"math/bits"
	"math/rand/v2"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// containerIndex is the placement index of outer, the stored text of a block's outermost
// container, the block at the document's top level that holds it (refs.OutermostContainers,
// refs.OutermostContainerAt), in which each text of a block that the container holds is placed
// (place). ends is where each line of outer ends, in order: the place of each newline of outer,
// and then outer's end. hashes is the hash (placementHashStep) of outer's bytes before each of
// those places, in the same order, the last of them the whole of outer's, so that the hash of
// outer's bytes from one newline to a later one, or to outer's end, is two of them and one product
// apart. facts is the container syntax the parser records in outer (containerFacts), which says
// what the containers at a place write before a block's later lines. Beside outer, which it shares
// and does not copy, the index holds 12 bytes for each line of outer, 4 for where it ends and 8
// for the hash before that, and the facts. A place fits an int32, since each stored text is a
// Postgres text value, which holds 1 GB at most.
type containerIndex struct {
	outer  string
	ends   []int32
	hashes []uint64
	facts  containerFacts
}

// newContainerIndex is the placement index of outer. An error is the Markdown engine's, which
// reads outer's container syntax.
func newContainerIndex(outer string) (*containerIndex, error) {
	facts, err := readContainerFacts(outer)
	if err != nil {
		return nil, err
	}
	lines := strings.Count(outer, "\n") + 1
	index := &containerIndex{
		outer:  outer,
		ends:   make([]int32, 0, lines),
		hashes: make([]uint64, 0, lines),
		facts:  facts,
	}
	var hash uint64
	for at := range len(outer) {
		if outer[at] == '\n' {
			index.ends = append(index.ends, int32(at))
			index.hashes = append(index.hashes, hash)
		}
		hash = placementHashStep(hash, outer[at])
	}
	index.ends = append(index.ends, int32(len(outer)))
	index.hashes = append(index.hashes, hash)
	return index, nil
}

// place places text, the stored text of a document's block that the index's container holds, in
// the container's text outer, and spends from left, what the request has left of
// placementWorkMax. Both texts are slices of one markdown of the document. A block at the top
// level starts its line, so outer's first line starts at column 0 with the container's own
// syntax, and each of its later lines starts at column 0 too. So the line of outer that text starts
// on is the document's whole line, and its bytes before text's first byte, the block's lead, are
// what every container of the block writes on that line, the outermost and each one inside it.
// cuts is what those containers take off each of the block's later lines, read off the content
// starts the parser recorded for them at the block's place (containerFacts.cuts).
//
// The block index records which blocks hold the block and not where in them it stands, so text is
// found in outer: at a place past outer's first byte, where the outermost container's own syntax
// stands, at which the facts read a lead of container syntax (containerFacts.prefix) and from
// which outer's bytes are text's up to where a line of outer ends, as the block's own bytes end,
// since the renderer ends each block where a line ends. found is whether such a place holds text,
// and cuts are the first such place's; ambiguous is whether a later such place's lead writes
// another prefix. They are nil and false where text holds one line, which has no later line, and
// where no place's bytes are text's, which texts of one markdown do not give. unplaced is whether
// the placement passes left: a test that passes the hashes is charged to it, and where left holds
// less than one such test's charge, place stops there and answers unplaced with no cuts, and left
// keeps what it held.
//
// text holds a newline, so its bytes stand at a place of outer only where its first line ends the
// line of outer the place is on, and its first newline is that line's: each line of outer that ends
// in a newline has one place text can start at, that newline less the length of text's first line,
// and none where that place is before the line's start or at outer's first byte. Each such place is
// tested, line by line. Its end, where text from it ends, must be a line's end: the newline that
// stands as many newlines past the line's own as text holds, or outer's end where outer holds
// exactly that many newlines from the line's own on, which one compare of two places tells, and
// which also says that outer's bytes from the line's newline to the end hold as many lines as
// text's later lines. Then the hash of those bytes must be the hash of text's bytes from its first
// newline on (hashes), which one product tells, and which two different strings of that length
// share only by chance (placementHashBase). A place that passes both is charged 1, and the bytes of
// text's first line and of the place's lead, which the test then reads: it compares outer's bytes
// before the line's newline with text's first line, and where they agree the facts read the
// place's lead, up to its first byte that is no container's syntax and no space. Up to the first
// place whose bytes are text's, where the facts read a lead, the bytes of text's later lines are
// compared too, and cuts are read at the first where they agree. Past it the hashes stand for
// those bytes: place stops at the first later place whose lead writes another prefix, where
// ambiguous is true, and where no later place's does, ambiguous is false.
//
// So placing text costs the hash of its later lines; at each line of outer, a test of index
// arithmetic and one compare, and one product where that compare agrees; the work charged to
// left, beside one compare of text's later lines at the first place whose bytes are text's, and at
// another only by chance; and the cuts of that one place, a walk of the containers around it and
// of text's later lines. The time grows with len(text), the lines and the containers of outer and
// the work charged, which left bounds, and not with outer's other bytes. A request reads each
// distinct outermost container's bytes once, into one index, and places each distinct text of its
// blocks in that container once (containerPlacements).
//
// The first such place is the block's own unless the outermost container holds the same bytes
// before it, in another block. Each line of a block's text after the first carries the prefix its
// place writes, and the facts read a lead only where it is container syntax and spaces, so the
// code of a code block holds such bytes only after a lead of spaces and the containers' own
// syntax; such bytes after a lead that writes the same prefix, as where each item of a list holds
// the same code block, have the same containers around them, which go on to the same lines of the
// same bytes, so they give the block its own cuts wherever they stand. outer alone cannot tell
// which place is the block's, so the block is ambiguous where two places write different
// prefixes, before its own or after it: its read takes its cuts from its document's parse, which
// names the bytes of each nested block in the markdown, where it can (calledFootnotes,
// rangedPrefix), and the first place's cuts where it cannot (documentBlockPrefix). The block's own
// place is one of them, so where every place writes one prefix, the cuts are the block's, the only
// ones the parse could answer: the block takes them and reads no document, where a parse would
// spend one of the request's footnoteDocumentsMax places and could leave a document's footnote
// definitions unread for nothing. A later place whose hashes agree with text's later lines and
// whose bytes there are not text's, which comes only by chance, can only make ambiguous a block
// that is not, whose read then spends one parse that answers those same cuts: testing the places
// past the first without comparing the bytes of text's later lines changes no tree.
func (index *containerIndex) place(text string, left *int) (cuts []int, found, ambiguous, unplaced bool) {
	outer := index.outer
	first := strings.IndexByte(text, '\n')
	if first < 0 || len(text) >= len(outer) {
		return nil, false, false, false
	}
	later, lines := len(text)-first, strings.Count(text[first:], "\n")
	if lines >= len(index.ends) {
		return nil, false, false, false
	}
	starts, ends, hashes := index.ends[:len(index.ends)-lines], index.ends[lines:], index.hashes
	var want uint64
	weight := uint64(1)
	for at := first; at < len(text); at++ {
		want = placementHashStep(want, text[at])
		weight = placementTimes(weight, placementHashBase)
	}
	var prefix string
	for at, newline := range starts {
		end := int(ends[at])
		if end-int(newline) != later {
			continue
		}
		start, lead := int(newline)-first, 0
		if at > 0 {
			lead = int(starts[at-1]) + 1
		}
		if start < lead || start == 0 {
			continue
		}
		sum := placementTimes(hashes[at], weight) + want
		if sum >= placementHashModulus {
			sum -= placementHashModulus
		}
		if hashes[at+lines] != sum {
			continue
		}
		charge := 1 + first + start - lead
		if *left < charge {
			return nil, false, false, true
		}
		*left -= charge
		if outer[start:newline] != text[:first] {
			continue
		}
		other, accepted := index.facts.prefix(outer, start)
		if !accepted {
			continue
		}
		if !found {
			if outer[newline:end] == text[first:] {
				cuts, found = index.facts.cuts(outer, start, text)
				prefix = other
			}
			continue
		}
		if other != prefix {
			return cuts, true, true, false
		}
	}
	return cuts, found, false, false
}

// placementWorkMax is the work that the placements of one request's document blocks in their
// outermost containers may spend on the tests that pass the hashes (containerIndex.place): each
// such test is charged 1, and the bytes of the text's first line and of the place's lead that it
// then reads. A block whose placement would pass what its request has left is unplaced
// (blockPlacement): its read takes its cuts from the container facts of its document's parse at
// its place, within the request's footnoteDocumentsMax documents (calledFootnotes), and past
// those reads as its stored text stands, with no cuts (documentBlockPrefix).
//
// Its size is set from a measurement on this service's pod, gVisor on 2 CPUs, of one request
// placing 256 blocks in one container of about a mebibyte, once with 3,000,000 left and once with
// none: the work the bound admits took what the medians of five runs of each differ by. It took
// 4.7 ms where each test was charged 8, the copies of 256 paragraphs whose later lines all agree
// of check c-placed-crafted-cost's distinct-copies; 7.9 ms where each was charged 4,304, mostly a
// lead of 4,002 spaces that the prefix reader reads up to the `x` after them, in a code block whose
// lines are those spaces and 300 `x` beside paragraphs of 1 to 256 `x`; and 0.16 ms where each was
// charged 2,004, mostly a first line of 2,001 bytes compared, in copies of 256 paragraphs whose
// first lines differ in their last three bytes alone. Reading the container's bytes into its index
// took 4.0 to 4.8 ms beside it. An ordinary request spends far less: the 256 paragraphs of check
// c-placed-request-cost, each with a first line of 2,037 bytes and a backslash, spend 522,496, and
// the list of check c-placed-cost and each row of check c-open-fence at most 51.
const placementWorkMax = 3_000_000

// placementHashModulus is the Mersenne prime 2^61 − 1, modulo which a container's placement index
// takes hashes (containerIndex).
const placementHashModulus = 1<<61 - 1

// placementHashBase is the base of a container's placement hashes (placementHashStep), drawn
// once for the process at random from 2 to placementHashModulus − 1, as pmdoc's footnoteHashBase
// is, so that no document can be written whose container holds, at a place a block may start,
// bytes as long as the block's lines after the first that share their hash and not their bytes but
// by chance: two strings of n bytes that differ are two polynomials that differ, which share a hash
// at n−1 of the bases at most, a chance below n in 2^61 at each place a placement tests
// (containerIndex.place).
var placementHashBase = 2 + rand.Uint64N(placementHashModulus-2)

// placementHashStep is the hash of a string with b after it, where hash is the string's. The hash
// of a string is the polynomial whose coefficients are its bytes, the last byte the constant,
// taken at placementHashBase modulo placementHashModulus, and the empty string's is 0, so a
// string's hash is its bytes taken in by this step from the first. The hash of a string is the
// hash of its first m bytes times the base to the power of its length less m, plus the hash of its
// bytes from m on, so the hash of the bytes between two places of a text is the hashes of the
// text's prefixes that end at them and one product apart (containerIndex.place).
func placementHashStep(hash uint64, b byte) uint64 {
	hash = placementTimes(hash, placementHashBase) + uint64(b)
	if hash >= placementHashModulus {
		hash -= placementHashModulus
	}
	return hash
}

// placementTimes is a times b modulo placementHashModulus, for a and b below it. The product of
// two numbers under 2^61 is under 2^122, and 2^61 is 1 modulo the modulus, so the product's bits
// from the 61st up, which are under the modulus, added to the 61 bits under them, are the product
// modulo the modulus but for at most the modulus once more.
func placementTimes(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	product := (hi<<3 | lo>>61) + lo&placementHashModulus
	if product >= placementHashModulus {
		product -= placementHashModulus
	}
	return product
}

func lineStart(text string, at int) int {
	return strings.LastIndexByte(text[:at], '\n') + 1
}

// rangedPrefix is what the containers of the block whose bytes are text in markdown, its document's
// markdown, take off each of its lines after the first, at the first range of nested that holds
// them (footnoteParse.Nested), read off facts, markdown's container facts, at that place
// (containerFacts.cuts), and false where no range holds them.
func rangedPrefix(markdown string, facts containerFacts, nested [][2]int, text string) (cuts []int, found bool) {
	for _, span := range nested {
		if markdown[span[0]:span[1]] == text {
			cuts, _ = facts.cuts(markdown, span[0], text)
			return cuts, true
		}
	}
	return nil, false
}

// blockPlacement is where a document's block stands among its containers: cuts, what they take
// off each of its lines after the first (containerFacts.cuts), nil for none; whether the block is
// ambiguous; and whether it is unplaced.
type blockPlacement struct {
	cuts                []int
	ambiguous, unplaced bool
}

// documentBlockPrefix is the placement (blockPlacement) of a document's block whose stored text
// is whole, where container, where not nil, is the placement index (containerIndex) of the stored
// text of its outermost container, as the block index records it (refs.OutermostContainers,
// refs.OutermostContainerAt), and left is what the request has left of placementWorkMax: whole
// placed in that index (containerIndex.place), where that finds it. A block whose places all cut
// its lines alike takes those cuts, which are its own place's, and is not ambiguous. A text of one
// line has no later line, so it takes no cuts and is placed.
//
// Otherwise the block is unplaced and takes no cuts of its own: its read takes the cuts the
// container facts of its document's parse read at the block's place (calledFootnotes,
// rangedPrefix), and a block that parse finds at no nested place, such as one at the document's top
// level, keeps none. That is where the block index records no container of the block: container
// is nil, as for a block at the document's top level, a block whose outermost container cannot be
// read, and a block whose row the graph backfill named with no parent_block_id before a reindex
// set it, which the index cannot tell from a block at the top level (heldContainer). It is also
// where the placement finds whole nowhere in the container's text, and where it passes left.
func documentBlockPrefix(container *containerIndex, whole string, left *int) blockPlacement {
	if !strings.Contains(whole, "\n") {
		return blockPlacement{}
	}
	if container != nil {
		cuts, found, ambiguous, unplaced := container.place(whole, left)
		if found && !unplaced {
			return blockPlacement{cuts: cuts, ambiguous: ambiguous}
		}
	}
	return blockPlacement{unplaced: true}
}

// heldContainer is the placement index of outer, where held, and nil where not. An error is the
// Markdown engine's (newContainerIndex).
func heldContainer(outer string, held bool) (*containerIndex, error) {
	if !held {
		return nil, nil
	}
	return newContainerIndex(outer)
}

// containerPlacements is the placement (documentBlockPrefix) of each of blocks, the document
// blocks of one request in the order the request names them, whose stored texts are texts, in the
// outermost container that holds it, as outermost answers them (refs.OutermostContainers), each
// spending from left, what the request has left of placementWorkMax. The blocks are taken
// container by container, in the order in which blocks first names a block of each, and in the
// order of blocks within each: the placement index (containerIndex) of a container's text is made
// once, each distinct text of its blocks is placed in it once, the answer standing for every block
// of that text, and the index is dropped once the container's blocks are placed. So a request
// reads each distinct container's bytes once and holds one container's index at a time, each
// distinct text costs one test in constant time at each line of its container beside the work
// charged to left, and the order of blocks alone decides at which block the placements pass left.
// A block outermost names no container of is unplaced, as a block whose containers the block
// index does not record is. An error is the Markdown engine's (newContainerIndex).
func containerPlacements(outermost refs.Outermost, blocks []refs.DocumentBlock, texts []string, left *int) ([]blockPlacement, error) {
	placed := make([]blockPlacement, len(blocks))
	var containers []refs.DocumentBlock
	held := map[refs.DocumentBlock][]int{}
	for at, block := range blocks {
		holder, ok := outermost.Holders[block]
		if !ok {
			placed[at] = documentBlockPrefix(nil, texts[at], left)
			continue
		}
		if _, seen := held[holder]; !seen {
			containers = append(containers, holder)
		}
		held[holder] = append(held[holder], at)
	}
	// byText is the placement of each distinct text of one container's blocks placed so far,
	// emptied for each container, since a text's placement in one container does not stand for
	// its placement in another.
	byText := map[string]blockPlacement{}
	for _, holder := range containers {
		index, err := newContainerIndex(outermost.Texts[holder])
		if err != nil {
			return nil, err
		}
		clear(byText)
		for _, at := range held[holder] {
			placement, done := byText[texts[at]]
			if !done {
				placement = documentBlockPrefix(index, texts[at], left)
				byText[texts[at]] = placement
			}
			placed[at] = placement
		}
	}
	return placed, nil
}

// withoutPrefix is whole, the stored text of a document's block, with what the block's containers
// write before each of its lines after the first taken off: cuts, the bytes they take off each of
// those lines in order, read off the parser's container facts at the block's place
// (containerFacts.cuts, by way of containerIndex.place, rangedPrefix and visitTypedBlocks), a line
// past the end of cuts keeping all it holds. The text is the document's markdown from the block's
// first byte to its last, so its first line starts past the containers' syntax and is kept as it
// stands. Read alone, the prefix changes the block: a fenced code block's or a typed block's
// closing fence four columns in, or after a `>`, closes nothing, a paragraph's line in a quote that
// starts with `>` opens a quote of its own, and a list item's line two columns in opens a list
// inside the item before it. No cuts answer whole, with nothing allocated.
func withoutPrefix(whole string, cuts []int) string {
	if len(cuts) == 0 {
		return whole
	}
	first, rest, found := strings.Cut(whole, "\n")
	if !found {
		return whole
	}
	var written strings.Builder
	written.Grow(len(whole))
	written.WriteString(whole[:len(first)+1])
	index := 0
	for line := range strings.Lines(rest) {
		cut := 0
		if index < len(cuts) {
			cut = min(cuts[index], len(line))
		}
		written.WriteString(line[cut:])
		index++
	}
	return written.String()
}
