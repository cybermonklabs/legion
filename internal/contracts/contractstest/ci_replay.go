package contractstest

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/internal/contracts"
)

// Replay is a parked delivery that a reader of the CI lane takes again from the lane.
type Replay struct {
	Kind, Repo, Delivery string
	Of                   contracts.ReplayOf
	Body                 json.RawMessage
}

// Envelope is the lane's message of r, in the wire form that contracts.DecodeCIRepair reads. No
// production code writes one.
func (r Replay) Envelope() contracts.Envelope {
	payload, err := json.Marshal(struct {
		Repair   bool               `json:"repair"`
		Kind     string             `json:"kind"`
		Repo     string             `json:"repo"`
		Reason   string             `json:"reason"`
		Delivery string             `json:"delivery"`
		ReplayOf contracts.ReplayOf `json:"replay_of"`
		Body     json.RawMessage    `json:"body"`
	}{true, r.Kind, r.Repo, contracts.RepairReplay, r.Delivery, r.Of, r.Body})
	if err != nil {
		panic(fmt.Sprintf("contractstest: encode the replay of %s: %v", r.Delivery, err))
	}
	owner, repo, _ := strings.Cut(r.Repo, "/")
	id := fmt.Sprintf("replay:%s:%d:%d", r.Kind, r.Of.StreamEpoch, r.Of.StreamSeq)
	return contracts.Envelope{
		Source: contracts.CIRepairSource, SourceEventID: id, DedupeKey: id,
		Topic: contracts.GithubCIRepairSubject(owner, repo), IssuedAt: contracts.NowMillis(),
		PayloadSummary: fmt.Sprintf("replay %s %s stream_seq %d", r.Kind, r.Repo, r.Of.StreamSeq),
		Payload:        string(payload),
	}
}
