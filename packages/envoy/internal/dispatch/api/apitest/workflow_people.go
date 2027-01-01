//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type PeopleSnapshotRead struct {
	Asks []struct {
		PeopleTestAsk
		Wait *struct {
			PeopleTestWait
			Declared *PeopleTestSource `json:"declared"`
			AckID    *int64            `json:"acknowledged_event_id"`
			TaskKey  *string           `json:"task_key"`
			Attempt  *string           `json:"attempt"`
		} `json:"wait"`
	} `json:"asks"`
	People *struct {
		Asks      []PeopleTestAsk `json:"asks"`
		Approvals []struct {
			Artifact string                `json:"artifact_id"`
			Review   *model.ArtifactReview `json:"review"`
		} `json:"approvals"`
		Waits  []PeopleTestWait `json:"waits"`
		Status struct {
			Value   string            `json:"value"`
			Changed *PeopleTestSource `json:"changed"`
		} `json:"status"`
		Notices []struct {
			ID        string `json:"id"`
			Recipient string `json:"recipient"`
			Attempt   int    `json:"attempt"`
			SourceID  string `json:"source_id"`
		} `json:"notices"`
	} `json:"people"`
}

type PeopleTestAsk struct {
	ID       string            `json:"id"`
	Link     string            `json:"link"`
	Kind     string            `json:"kind"`
	State    string            `json:"state"`
	Author   model.Actor       `json:"author"`
	Opened   PeopleTestSource  `json:"opened"`
	Answered *PeopleTestSource `json:"answered"`
	Answer   *model.AskAnswer  `json:"answer"`
	Revision int               `json:"revision"`
}

type PeopleTestWait struct {
	ID           string            `json:"id"`
	AskID        string            `json:"ask_id"`
	AskRevision  int               `json:"ask_revision"`
	Link         string            `json:"link"`
	Answer       *PeopleTestSource `json:"answered"`
	Acknowledged *PeopleTestSource `json:"acknowledged"`
	Disposition  string            `json:"disposition"`
	Current      bool              `json:"current"`
}

type PeopleTestSource struct {
	ID    int64       `json:"event_id"`
	Seq   int         `json:"sequence"`
	At    time.Time   `json:"at"`
	Actor model.Actor `json:"actor"`
}
