package core

import (
	"bytes"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

const AdvancesIssueNotFoundText = "advances issue %s not found"

// PriorityRefusals are the refusals of an issue write whose words can name a strategic priority or the revision of an issue's priorities.
var PriorityRefusals = []apicode.Code{apicode.AdvancesInput, apicode.AdvancesRevision}

var unreadPriorities = map[string]json.RawMessage{"advances": json.RawMessage(`[]`), "advances_revision": json.RawMessage(`0`)}

func hidePriorities(kind string, payload map[string]json.RawMessage) (changed bool) {
	if !contracts.IsDispatchIssueEvent(kind) {
		return false
	}
	for member, none := range unreadPriorities {
		if held, named := payload[member]; named && !bytes.Equal(held, none) {
			payload[member], changed = none, true
		}
	}
	return changed
}
