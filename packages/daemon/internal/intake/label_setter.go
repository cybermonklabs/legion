package intake

import (
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func LabelSetter(events []json.RawMessage) (string, error) {
	setter, labelled := "", false
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return "", err
		}
		if event.Type != "issue.created" && event.Type != "issue.updated" {
			continue
		}
		now := dispatch.CarriesLegionLabel(event.Labels)
		if now && !labelled {
			setter = event.ActorKind
		}
		labelled = now
	}
	return setter, nil
}
