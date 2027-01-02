package plan

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/blockref"
)

type PlaceKind string

const (
	PlaceTop     PlaceKind = "top"
	PlacePart    PlaceKind = "part"
	PlaceElement PlaceKind = "element"
)

type Place struct {
	Kind PlaceKind
	Task string
}

func Places(blocks []Block, parents map[string]string) (map[string]Place, error) {
	tasks := make(map[string]Block, len(blocks))
	order := make(map[string]int, len(blocks))
	for at, block := range blocks {
		if block.Type == TaskBlockType {
			tasks[block.ID] = block
			order[block.ID] = at
		}
	}
	switch cycle := cycleOf(blocks, tasks, parents, order); {
	case len(cycle) == 1:
		return nil, fmt.Errorf("task block %s stands under itself, so it has no place in the plan", quoted(cycle[0]))
	case cycle != nil:
		names := make([]string, len(cycle))
		for i, id := range cycle {
			names[i] = quoted(id)
		}
		return nil, fmt.Errorf("task blocks %s stand under each other, so none of them has a place in the plan", listed(names))
	}
	places := make(map[string]Place, len(tasks))
	var placeOf func(id string) Place
	placeOf = func(id string) Place {
		if place, ok := places[id]; ok {
			return place
		}
		place := Place{Kind: PlaceTop}
		if above, ok := tasks[parents[id]]; ok {
			switch upper := placeOf(above.ID); {
			case upper.Kind == PlaceElement:
				place = Place{Kind: PlaceElement, Task: upper.Task}
			case above.Attributes["owner"] != "":
				place = Place{Kind: PlacePart, Task: above.ID}
			default:
				place = Place{Kind: PlaceElement, Task: above.ID}
			}
		}
		places[id] = place
		return place
	}
	for id := range tasks {
		placeOf(id)
	}
	return places, nil
}

func cycleOf(blocks []Block, tasks map[string]Block, parents map[string]string, order map[string]int) []string {
	const walking, settled = 1, 2
	state := make(map[string]int8, len(tasks))
	at := make(map[string]int, len(tasks))
	var first []string
	var walk []string
	for _, block := range blocks {
		if block.Type != TaskBlockType || state[block.ID] != 0 {
			continue
		}
		walk = walk[:0]
		for id := block.ID; ; {
			if state[id] == settled {
				break
			}
			if state[id] == walking {
				if cycle := fromFirst(walk[at[id]:], order); first == nil || order[cycle[0]] < order[first[0]] {
					first = cycle
				}
				break
			}
			state[id], at[id] = walking, len(walk)
			walk = append(walk, id)
			above, ok := tasks[parents[id]]
			if !ok {
				break
			}
			id = above.ID
		}
		for _, id := range walk {
			state[id] = settled
		}
	}
	return first
}

func fromFirst(cycle []string, order map[string]int) []string {
	start := 0
	for i, id := range cycle {
		if order[id] < order[cycle[start]] {
			start = i
		}
	}
	return append(append(make([]string, 0, len(cycle)), cycle[start:]...), cycle[:start]...)
}

func ParentOf(value, document string) (string, error) {
	words := strings.Fields(value)
	switch {
	case len(words) == 0:
		return "", nil
	case len(words) > 1 || !strings.HasPrefix(words[0], "dispatch://"):
		return "", fmt.Errorf("its parent %q is not one dispatch:// reference", quoted(value))
	case !strings.HasPrefix(words[0], document+"#b-"):
		return "", nil
	}
	id := blockref.ID(words[0])
	if id == "" {
		return "", fmt.Errorf("its parent %q names a block of this document by an id that does not decode", quoted(value))
	}
	return id, nil
}
