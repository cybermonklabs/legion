package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

// UnreadableWhy says which part of a row this build cannot read.
type UnreadableWhy string

const (
	UnreadableKind  UnreadableWhy = "kind"
	UnreadableCrit  UnreadableWhy = "crit"
	UnreadableShape UnreadableWhy = "shape"
	UnreadableValue UnreadableWhy = "value"
	// UnreadableAlias is a key that differs from a field's name only in case (outboxAlias).
	UnreadableAlias UnreadableWhy = "alias"
	// UnreadableLane is a row stored on a lane this build does not run: a newer build's lane,
	// whose order this build does not know, so none of its rows runs here.
	UnreadableLane UnreadableWhy = "lane"
)

// Unreadable identifies a row that this build must leave in place.
type Unreadable struct {
	Why    UnreadableWhy
	Detail string
}

func (u *Unreadable) String() string {
	return fmt.Sprintf("this build cannot read outbox row: %s: %s", u.Why, u.Detail)
}

// CritNames lists the top-level critical fields understood for each kind.
var CritNames = map[OutboxKind][]string{
	OutboxKindClaimRelease: {"session"},
	OutboxKindIssueSuspend: {"podUid", "turnStart"},
	OutboxKindMergeForward: {"why"},
}

type outboxBody struct {
	value string
	seen  bool
}

func (body *outboxBody) UnmarshalJSON(data []byte) error {
	body.seen = true
	return json.Unmarshal(data, &body.value)
}

func unreadableCrit(kind OutboxKind, raw json.RawMessage) *Unreadable {
	if raw == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return &Unreadable{Why: UnreadableCrit, Detail: "crit is not an array of strings"}
	}
	var names []json.RawMessage
	if err := json.Unmarshal(trimmed, &names); err != nil {
		return &Unreadable{Why: UnreadableCrit, Detail: err.Error()}
	}
	for _, item := range names {
		item = bytes.TrimSpace(item)
		if len(item) == 0 || item[0] != '"' {
			return &Unreadable{Why: UnreadableCrit, Detail: "crit contains a non-string"}
		}
		var name string
		if err := json.Unmarshal(item, &name); err != nil {
			return &Unreadable{Why: UnreadableCrit, Detail: err.Error()}
		}
		if !slices.Contains(CritNames[kind], name) {
			return &Unreadable{Why: UnreadableCrit, Detail: fmt.Sprintf("unknown critical name %q for %s", name, kind)}
		}
	}
	return nil
}
