package going

// The reads a block's spec names as its source (blocks.go): each is a read Dispatch serves, which
// the server runs after the answer to fill the block. The card's call is offered none of them as
// a tool: it answers from its seed.
const (
	// ReadRoster is GET /api/v1/agents: Dispatch's copy of the listener's session list, each
	// session with its open asks, its last activity and the claims it holds, and each gone session
	// that still holds a claim, or the sessions Dispatch's own rows name when the listener is
	// unavailable.
	ReadRoster = "read_roster"
	// ReadProgress is GET /api/v1/issues' counts: an issue's task and child progress, or a
	// project's issues by status.
	ReadProgress = "read_progress"
	// ReadArchitecture is GET /api/v1/projects/{key}/architecture's per-component counts.
	ReadArchitecture = "read_architecture"
	// ReadProjectActivity is GET /api/v1/projects/{key}/activity: the events of a project's
	// issues counted by kind per ISO week.
	ReadProjectActivity = "read_project_activity"
	// ReadDelivery is GET /api/v1/delivery/measures, /timeline and /pipeline.
	ReadDelivery = "read_delivery"
)

// Read is what one read answered: tables of flat records, which a block's spec names by table and
// field, and the facts that are no table (the project read, the roster's source and age). Every
// number a block shows is a value of one of these tables.
type Read struct {
	Facts  map[string]any              `json:"facts,omitempty"`
	Tables map[string][]map[string]any `json:"tables"`
}
