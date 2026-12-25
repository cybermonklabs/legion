package stateevent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const (
	KindChange    = "state_change"
	KindAdmission = "state_admission"
	KindFlow      = "state_flow"
	KindBoot      = "state_boot"
)

const MessageBound = 900_000

// EventBound leaves room within MessageBound for the message frame and the event fields around
// one event's body.
const EventBound = MessageBound - 4096

func Carried(encoded []byte) int {
	return len(encoded) + bytes.Count(encoded, []byte{'"'}) + bytes.Count(encoded, []byte{'\\'})
}

type Change struct {
	Project string        `json:"project"`
	Run     string        `json:"run"`
	Issue   string        `json:"issue"`
	Changes []FieldChange `json:"changes"`
}

type Field string

const (
	FieldPhase      Field = "phase"
	FieldTree       Field = "tree"
	FieldSlot       Field = "slot"
	FieldWaitingOn  Field = "waitingOn"
	FieldClaim      Field = "claim"
	FieldStepRole   Field = "stepRole"
	FieldGeneration Field = "generation"
	FieldDesignGate Field = "designGate"
)

var Fields = []Field{FieldPhase, FieldTree, FieldSlot, FieldWaitingOn, FieldClaim, FieldStepRole, FieldGeneration, FieldDesignGate}

var (
	GateOpen   = json.RawMessage(`"open"`)
	GateClosed = json.RawMessage(`"closed"`)
)

type FieldChange struct {
	Field Field           `json:"field"`
	Role  claim.Role      `json:"role,omitempty"`
	Step  string          `json:"step,omitempty"`
	Old   json.RawMessage `json:"old"`
	New   json.RawMessage `json:"new"`
}

type Admission struct {
	Project   string          `json:"project"`
	Run       string          `json:"run"`
	Admission json.RawMessage `json:"admission"`
}

// Flow carries the flow decisions one admission pass wrote, in the order it wrote them, beside
// the admission block of the same transaction and never in it: a reader applies the entries
// without replacing the block.
type Flow struct {
	Project string          `json:"project"`
	Run     string          `json:"run"`
	Entries json.RawMessage `json:"entries"`
}

type Boot struct {
	Project       string          `json:"project"`
	Run           string          `json:"run"`
	Settings      json.RawMessage `json:"settings"`
	SchemaVersion int64           `json:"schemaVersion"`
}

var Null = json.RawMessage("null")

const Unrecorded phase.Phase = "unrecorded"

func (c Change) Validate() error {
	if err := checkRow(KindChange, c.Project, c.Run); err != nil {
		return err
	}
	if !claim.IsIssueKey(c.Issue) {
		return fmt.Errorf("a state change names the issue %q, which is no issue key", c.Issue)
	}
	if len(c.Changes) == 0 {
		return fmt.Errorf("a state change of %s names no field the write moved", c.Issue)
	}
	for _, change := range c.Changes {
		if !slices.Contains(Fields, change.Field) {
			return fmt.Errorf("a state change of %s names the field %q, which is none of %v", c.Issue, change.Field, Fields)
		}
		if change.Field == FieldClaim && !claim.IsRole(change.Role) {
			return fmt.Errorf("a claim change of %s names the role %q, which is no role of a claim: a name of the role grammar other than the controller's and the sub-owner's", c.Issue, change.Role)
		}
		if change.Field != FieldClaim && change.Role != "" {
			return fmt.Errorf("a %s change of %s names the role %q; only a claim change names one", change.Field, c.Issue, change.Role)
		}
		if change.Field == FieldDesignGate && change.Step == "" {
			return fmt.Errorf("a designGate change of %s names no step of the design gate", c.Issue)
		}
		if change.Field != FieldDesignGate && change.Step != "" {
			return fmt.Errorf("a %s change of %s names the step %q; only a designGate change names one", change.Field, c.Issue, change.Step)
		}
		if !json.Valid(change.Old) || !json.Valid(change.New) {
			return fmt.Errorf("a %s change of %s carries an old or a new value that is no JSON value; write null as null", change.Field, c.Issue)
		}
	}
	return nil
}

func (a Admission) Validate() error {
	if err := checkRow(KindAdmission, a.Project, a.Run); err != nil {
		return err
	}
	if !jsonObject(a.Admission) {
		return fmt.Errorf("a state admission of %s carries no admission block", a.Project)
	}
	return nil
}

func (f Flow) Validate() error {
	if err := checkRow(KindFlow, f.Project, f.Run); err != nil {
		return err
	}
	if !jsonArray(f.Entries) {
		return fmt.Errorf("a state flow row of %s carries no flow entries", f.Project)
	}
	return nil
}

func (b Boot) Validate() error {
	if err := checkRow(KindBoot, b.Project, b.Run); err != nil {
		return err
	}
	if !jsonObject(b.Settings) {
		return fmt.Errorf("a state boot of %s carries no settings", b.Project)
	}
	if b.SchemaVersion < 0 {
		return fmt.Errorf("a state boot of %s carries the schema version %d, which no store records", b.Project, b.SchemaVersion)
	}
	return nil
}

func checkRow(kind, project, run string) error {
	if !claim.IsProjectKey(project) {
		return fmt.Errorf("a %s row names the project %q, which is no bare Dispatch project key", kind, project)
	}
	if run == "" {
		return fmt.Errorf("a %s row names no run", kind)
	}
	return nil
}

func jsonObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return json.Valid(trimmed) && len(trimmed) > 0 && trimmed[0] == '{'
}

func jsonArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '[' {
		return false
	}
	var entries []json.RawMessage
	return json.Unmarshal(trimmed, &entries) == nil && len(entries) > 0
}
