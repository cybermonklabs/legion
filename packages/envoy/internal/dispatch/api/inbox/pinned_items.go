package inbox

import (
	"context"
	"slices"
	"strings"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const pinnedItemPrefix = "pinned_items:"

var pinnedItemKinds = []string{"ask", "comment", "event", "handoff"}

func pinnedItemOf(stored string) (markops.PinnedItemV2, bool) {
	pin, prefixed := strings.CutPrefix(stored, pinnedItemPrefix)
	kind, id, _ := strings.Cut(pin, ":")
	if kind == "message" {
		kind = "comment"
	}
	return markops.PinnedItemV2{Kind: kind, ID: markTargetID(kind, id)}, prefixed && slices.Contains(pinnedItemKinds, kind) && id != ""
}

func pinnedItemsOf(stored []string) []markops.PinnedItemV2 {
	var items []markops.PinnedItemV2
	for _, pin := range stored {
		if item, fits := pinnedItemOf(pin); fits {
			items = append(items, item)
		}
	}
	return eachPinOnce(items)
}

func eachPinOnce(items []markops.PinnedItemV2) []markops.PinnedItemV2 {
	once, named := []markops.PinnedItemV2{}, map[markops.PinnedItemV2]bool{}
	for _, item := range items {
		item.ID = markTargetID(item.Kind, item.ID)
		if !named[item] {
			named[item] = true
			once = append(once, item)
		}
	}
	return once
}

func pinnedItemsRefusal(items []markops.PinnedItemV2) error {
	for index, item := range items {
		if !slices.Contains(pinnedItemKinds, item.Kind) {
			return core.Errorf(apicode.InvalidInput, "pinned_items[%d].kind must be one of %s", index, strings.Join(pinnedItemKinds, ", "))
		}
		if item.ID == "" {
			return core.Errorf(apicode.InvalidInput, "pinned_items[%d].id is required: the id of the pinned %s", index, item.Kind)
		}
	}
	return nil
}

func storedPins(ctx context.Context, q core.Queryer, held []string, items []markops.PinnedItemV2) ([]string, error) {
	storedAs := map[markops.PinnedItemV2][]string{}
	var others []string
	for _, pin := range held {
		if item, fits := pinnedItemOf(pin); fits {
			storedAs[item] = append(storedAs[item], pin)
		} else {
			others = append(others, pin)
		}
	}
	items = eachPinOnce(items)
	if slices.Equal(items, pinnedItemsOf(held)) {
		return held, nil
	}
	var unheld []string
	for _, item := range items {
		if item.Kind == "comment" && storedAs[item] == nil {
			unheld = append(unheld, item.ID)
		}
	}
	messages, err := seenMarkTargets(ctx, q, "message", unheld)
	if err != nil {
		return nil, err
	}
	for _, id := range messages {
		storedAs[markops.PinnedItemV2{Kind: "comment", ID: id}] = []string{pinnedItemPrefix + "message:" + id}
	}
	pins := make([]string, 0, len(items)+len(others))
	for _, item := range items {
		if storedAs[item] == nil {
			storedAs[item] = []string{pinnedItemPrefix + item.Kind + ":" + item.ID}
		}
		pins = append(pins, storedAs[item]...)
	}
	return append(pins, others...), nil
}
