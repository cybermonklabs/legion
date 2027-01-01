package inbox

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type pinnedItemV2 struct {
	Kind string `json:"kind" required:"true" enum:"ask,comment,event,handoff"`
	ID   string `json:"id" required:"true"`
}

const pinnedItemPrefix = "pinned_items:"

var pinnedItemKinds = []string{"ask", "comment", "event", "handoff"}

func pinnedItemOf(stored string) (pinnedItemV2, bool) {
	pin, prefixed := strings.CutPrefix(stored, pinnedItemPrefix)
	kind, id, _ := strings.Cut(pin, ":")
	if kind == "message" {
		kind = "comment"
	}
	return pinnedItemV2{Kind: kind, ID: markTargetID(kind, id)}, prefixed && slices.Contains(pinnedItemKinds, kind) && id != ""
}

func pinnedItemsOf(stored []string) []pinnedItemV2 {
	var items []pinnedItemV2
	for _, pin := range stored {
		if item, fits := pinnedItemOf(pin); fits {
			items = append(items, item)
		}
	}
	return eachPinOnce(items)
}

func eachPinOnce(items []pinnedItemV2) []pinnedItemV2 {
	once, named := []pinnedItemV2{}, map[pinnedItemV2]bool{}
	for _, item := range items {
		item.ID = markTargetID(item.Kind, item.ID)
		if !named[item] {
			named[item] = true
			once = append(once, item)
		}
	}
	return once
}

func pinnedItemsRefusal(items []pinnedItemV2) error {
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

func storedPins(ctx context.Context, q core.Queryer, held []string, items []pinnedItemV2) ([]string, error) {
	storedAs := map[pinnedItemV2][]string{}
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
		storedAs[pinnedItemV2{Kind: "comment", ID: id}] = []string{pinnedItemPrefix + "message:" + id}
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
