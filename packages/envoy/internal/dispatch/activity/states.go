package activity

// The groups of a session's time. Every reader that splits the store's states of a session's hour
// takes the group of each state from StateGroup, so the same hour reads the same on every page.
const (
	GroupWork              = "work"
	GroupWaiting           = "waiting"
	GroupStalled           = "stalled"
	GroupInterrupted       = "interrupted"
	GroupOutsideClassifier = "outside_classifier"
	GroupUnknown           = "unknown"
)

var stateGroups = map[string]string{
	"model":              GroupWork,
	"tool_work":          GroupWork,
	"message_wait":       GroupWaiting,
	"parked":             GroupWaiting,
	"poll_loop":          GroupWaiting,
	"stalled":            GroupStalled,
	"interrupted":        GroupInterrupted,
	"outside_classifier": GroupOutsideClassifier,
	"unknown_tool_kind":  GroupUnknown,
	"unknown_async":      GroupUnknown,
}

// StateGroup is the group of one state of a session's hour: work for model and tool_work; waiting
// for message_wait, parked and poll_loop; stalled; interrupted; outside_classifier; and unknown for
// unknown_tool_kind, unknown_async and every state this table does not name. unknown_tool_kind and
// unknown_async are time inside a tool or an asynchronous call that no record says is work or a
// wait, such as a shell call that may run or sleep.
func StateGroup(state string) string {
	if group, ok := stateGroups[state]; ok {
		return group
	}
	return GroupUnknown
}

// WorkStates are the states of GroupWork.
var WorkStates = []string{"model", "tool_work"}

// StateParts is a session's time in each group, in milliseconds.
type StateParts struct {
	Work              int64
	Waiting           int64
	Stalled           int64
	Interrupted       int64
	OutsideClassifier int64
	Unknown           int64
}

// PartsOf adds up the milliseconds of each state into its group (StateGroup).
func PartsOf(states map[string]int64) StateParts {
	var parts StateParts
	for state, ms := range states {
		switch StateGroup(state) {
		case GroupWork:
			parts.Work += ms
		case GroupWaiting:
			parts.Waiting += ms
		case GroupStalled:
			parts.Stalled += ms
		case GroupInterrupted:
			parts.Interrupted += ms
		case GroupOutsideClassifier:
			parts.OutsideClassifier += ms
		default:
			parts.Unknown += ms
		}
	}
	return parts
}
