package core

import (
	"context"
	"math/bits"
	"math/rand/v2"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const footnoteIndent = "    "

func containerPrefix(lead string) (prefix string, ok bool) {
	size, itself := 0, true
	for at := 0; at < len(lead); {
		length, spaces := containerSegment(lead[at:])
		if length == 0 {
			return "", false
		}
		if spaces == 0 {
			size += length
		} else {
			size, itself = size+spaces, false
		}
		at += length
	}
	if itself {
		return lead, true
	}
	var written strings.Builder
	written.Grow(size)
	for at := 0; at < len(lead); {
		length, spaces := containerSegment(lead[at:])
		if spaces == 0 {
			written.WriteString(lead[at : at+length])
		} else {
			writeSpaces(&written, spaces)
		}
		at += length
	}
	return written.String(), true
}

func containerSegment(rest string) (length, spaces int) {
	if rest == "" {
		return 0, 0
	}
	switch rest[0] {
	case ' ':
		return 1, 0
	case '>':
		if strings.HasPrefix(rest[1:], " ") {
			return 2, 0
		}
		return 1, 0
	case '[':
		label := footnoteLabel(rest)
		if label == 0 || !strings.HasPrefix(rest[label:], " ") {
			return 0, 0
		}
		return label + 1, len(footnoteIndent)
	}
	marker := containerMarker(rest)
	if marker == 0 || !strings.HasPrefix(rest[marker:], " ") {
		return 0, 0
	}
	if task := rest[marker+1:]; strings.HasPrefix(task, "[ ] ") || strings.HasPrefix(task, "[x] ") {
		return marker + 1 + len("[ ] "), marker + 1
	}
	return marker + 1, marker + 1
}

func footnoteLabel(rest string) int {
	label, definition := strings.CutPrefix(rest, "[^")
	for at := 0; definition && at < len(label); at++ {
		switch label[at] {
		case '\\':
			at++
		case ']':
			if !strings.HasPrefix(label[at+1:], ":") {
				return 0
			}
			return len("[^") + at + len("]:")
		}
	}
	return 0
}

type containerIndex struct {
	outer  string
	ends   []int32
	hashes []uint64
}

func newContainerIndex(outer string) *containerIndex {
	lines := strings.Count(outer, "\n") + 1
	index := &containerIndex{
		outer:  outer,
		ends:   make([]int32, 0, lines),
		hashes: make([]uint64, 0, lines),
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
	return index
}

func (index *containerIndex) place(text string, left *int) (prefix string, ambiguous, unplaced bool) {
	outer := index.outer
	first := strings.IndexByte(text, '\n')
	if first < 0 || len(text) >= len(outer) {
		return "", false, false
	}
	later, lines := len(text)-first, strings.Count(text[first:], "\n")
	if lines >= len(index.ends) {
		return "", false, false
	}
	starts, ends, hashes := index.ends[:len(index.ends)-lines], index.ends[lines:], index.hashes
	var want uint64
	weight := uint64(1)
	for at := first; at < len(text); at++ {
		want = placementHashStep(want, text[at])
		weight = placementTimes(weight, placementHashBase)
	}
	found := false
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
			return "", false, true
		}
		*left -= charge
		if outer[start:newline] != text[:first] {
			continue
		}
		other, accepted := containerPrefix(outer[lead:start])
		if !accepted {
			continue
		}
		if !found {
			if found = outer[newline:end] == text[first:]; found {
				prefix = other
			}
			continue
		}
		if other != prefix {
			return prefix, true, false
		}
	}
	return prefix, false, false
}

const PlacementWorkMax = 3_000_000

const placementHashModulus = 1<<61 - 1

var placementHashBase = 2 + rand.Uint64N(placementHashModulus-2)

func placementHashStep(hash uint64, b byte) uint64 {
	hash = placementTimes(hash, placementHashBase) + uint64(b)
	if hash >= placementHashModulus {
		hash -= placementHashModulus
	}
	return hash
}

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

func rangedPrefix(markdown string, nested [][2]int, text string) (prefix string, found bool) {
	for _, span := range nested {
		if markdown[span[0]:span[1]] == text {
			prefix, _ = containerPrefix(markdown[lineStart(markdown, span[0]):span[0]])
			return prefix, true
		}
	}
	return "", false
}

func fencePrefix(whole string) string {
	end := strings.LastIndexByte(whole, '\n')
	if end < 0 {
		return ""
	}
	last := whole[end+1:]
	fence := strings.TrimLeft(last, " >")
	if fence == "" || strings.Trim(fence, ":") != "" {
		return ""
	}
	opening, _, _ := strings.Cut(whole, "\n")
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(strings.TrimRight(opening, "\r")); !typed {
		return ""
	}
	return last[:len(last)-len(fence)]
}

type BlockPlacement struct {
	Prefix    string `json:"-" dispatch:"private"`
	Ambiguous bool   `json:"-" dispatch:"private"`
	Unplaced  bool   `json:"-" dispatch:"private"`
}

func documentBlockPrefix(container *containerIndex, whole string, left *int) BlockPlacement {
	if container != nil {
		prefix, ambiguous, unplaced := container.place(whole, left)
		if unplaced {
			return BlockPlacement{Prefix: fencePrefix(whole), Unplaced: true}
		}
		if prefix != "" || ambiguous {
			return BlockPlacement{Prefix: prefix, Ambiguous: ambiguous}
		}
	}
	return BlockPlacement{Prefix: fencePrefix(whole)}
}

func heldContainer(outer string, held bool) *containerIndex {
	if !held {
		return nil
	}
	return newContainerIndex(outer)
}

func (s *Server) DocumentBlockPlacements(ctx context.Context, blocks []refs.DocumentBlock, texts []string) ([]BlockPlacement, error) {
	var held []refs.DocumentBlock
	for at, block := range blocks {
		if strings.Contains(texts[at], "\n") {
			held = append(held, block)
		}
	}
	outermost, err := refs.OutermostContainers(ctx, s.Deps.Store.Pool, held)
	if err != nil {
		return nil, err
	}
	left := PlacementWorkMax
	return ContainerPlacements(outermost, blocks, texts, &left), nil
}

func ContainerPlacements(outermost refs.Outermost, blocks []refs.DocumentBlock, texts []string, left *int) []BlockPlacement {
	placed := make([]BlockPlacement, len(blocks))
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
	byText := map[string]BlockPlacement{}
	for _, holder := range containers {
		index := newContainerIndex(outermost.Texts[holder])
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
	return placed
}

func WithoutPrefix(whole, prefix string) string {
	if prefix == "" {
		return whole
	}
	first, rest, found := strings.Cut(whole, "\n")
	if !found {
		return whole
	}
	var written strings.Builder
	written.Grow(len(whole))
	written.WriteString(whole[:len(first)+1])
	for line := range strings.Lines(rest) {
		written.WriteString(line[carriedSegments(prefix, line):])
	}
	return written.String()
}

func carriedSegments(prefix, line string) int {
	at, on := 0, 0
	for at < len(prefix) {
		if prefix[at] == '>' {
			if on == len(line) || line[on] != '>' {
				return on
			}
			at, on = at+1, on+1
			if at < len(prefix) && prefix[at] == ' ' {
				at++
			}
			if on < len(line) && line[on] == ' ' {
				on++
			}
			continue
		}
		spaces := spacesAt(prefix, at)
		if spacesAt(line, on) < spaces {
			return on
		}
		at, on = at+spaces, on+spaces
	}
	return on
}

func spacesAt(text string, at int) int {
	return len(text[at:]) - len(strings.TrimLeft(text[at:], " "))
}
