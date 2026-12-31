package core

import (
	"context"
	"encoding/json"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	DefinitionAgentNone       = "none"
	DefinitionAgentWaiting    = "waiting"
	DefinitionAgentAnswered   = "answered"
	definitionAgentUnanswered = "unanswered"

	DefinitionDefining = "defining"
	DefinitionDefined  = "defined"
	DefinitionFailed   = "failed"
)

type DefinitionAgent struct {
	State      string     `json:"state"`
	Session    string     `json:"session,omitempty"`
	Question   string     `json:"question,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
}

type DefinitionRead struct {
	ID          string                `json:"id"`
	Person      string                `json:"person"`
	AskID       *string               `json:"ask_id"`
	ArtifactID  *string               `json:"artifact_id"`
	Version     *int                  `json:"version"`
	Words       []string              `json:"words"`
	Inputs      []string              `json:"inputs"`
	State       string                `json:"state,omitempty" enum:"defining,defined,failed"`
	Definitions []reviewer.Definition `json:"definitions"`
	Failure     string                `json:"failure,omitempty"`
	Agent       DefinitionAgent       `json:"agent"`
	Calls       []ReviewerCall        `json:"calls"`
	CreatedAt   time.Time             `json:"created_at"`
}

type DefinitionRecovery struct {
	DefinitionID string `json:"definition_id"`
}

// refuseDeletedAskDocument checks the document an ask's record reads: the one it is held in,
func RefuseDeletedAskDocument(ctx context.Context, q Queryer, documentID string) error {
	if documentID == "" {
		return nil
	}
	_, err := LoadLiveArtifactRowByID(ctx, q, documentID)
	return err
}

const DefinitionColumns = `id::text, person, ask_id::text, artifact_id::text, version, words, inputs, definitions,
	coalesce(failure, ''), calls, coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
	agent_answered_at, created_at, created_at + $2::interval, created_at + $2::interval > now(),
	(attempts is not null and finished_at is null)`

func ScanDefinition(row pgx.Row, after ...any) (DefinitionRead, error) {
	var (
		read               DefinitionRead
		definitions, calls []byte
		until              time.Time
		open               bool
		pending            bool
	)
	columns := []any{&read.ID, &read.Person, &read.AskID, &read.ArtifactID, &read.Version, &read.Words, &read.Inputs,
		&definitions, &read.Failure, &calls, &read.Agent.Session, &read.Agent.Question, &read.Agent.Answer,
		&read.Agent.AnsweredAt, &read.CreatedAt, &until, &open, &pending}
	if err := row.Scan(append(columns, after...)...); err != nil {
		return DefinitionRead{}, err
	}
	if err := json.Unmarshal(definitions, &read.Definitions); err != nil {
		return DefinitionRead{}, fmt.Errorf("read definition %s: %w", read.ID, err)
	}
	if err := json.Unmarshal(calls, &read.Calls); err != nil {
		return DefinitionRead{}, fmt.Errorf("read definition %s's calls: %w", read.ID, err)
	}
	switch {
	case pending:
		read.State = DefinitionDefining
	case read.Failure != "":
		read.State = DefinitionFailed
	default:
		read.State = DefinitionDefined
	}
	switch {
	case read.Agent.Question == "":
		read.Agent.State = DefinitionAgentNone
	case read.Agent.Answer != "":
		read.Agent.State = DefinitionAgentAnswered
	case open:
		read.Agent.State = DefinitionAgentWaiting
	default:
		read.Agent.State = definitionAgentUnanswered
	}
	if read.Agent.Question != "" {
		until = until.UTC()
		read.Agent.Until = &until
	}
	return read, nil
}
