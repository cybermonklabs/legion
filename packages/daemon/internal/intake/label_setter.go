package intake

import (
	"encoding/json"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// LabelSetter answers the kind of the actor who last set the legion label, and whether the daemon has written todo
// since then with the issue in no status but todo and triage after it.
func LabelSetter(events []json.RawMessage) (setter string, daemonTodoSince bool, err error) {
	labelled := false
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return "", false, err
		}
		if event.Type == "issue.created" || event.Type == "issue.updated" {
			now := dispatch.CarriesLegionLabel(event.Labels)
			if now && !labelled {
				setter, daemonTodoSince = event.ActorKind, false
			}
			labelled = now
		}
		switch event.Status {
		case "todo":
			daemonTodoSince = daemonTodoSince || event.DaemonActor
		case "triage":
		default:
			daemonTodoSince = false
		}
	}
	return setter, daemonTodoSince, nil
}
