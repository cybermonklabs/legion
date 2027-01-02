package model

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestPersonWordsEventTypesSQLListsDispatchEventTypes(t *testing.T) {
	t.Parallel()
	for _, quoted := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(PersonWordsEventTypesSQL, "("), ")"), ", ") {
		if eventType := strings.Trim(quoted, "'"); !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("PersonWordsEventTypesSQL lists %q, which is no Dispatch event type", eventType)
		}
	}
}
