// Package definitions holds what a client sends and reads of Dispatch's definitions.
package definitions

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// DefineInput is the words that a person selected, and the question or the document that holds them.
type DefineInput struct {
	AskID    string   `json:"ask_id" doc:"The question that holds the words, a decision block's included. A request names this or document, and not both."`
	Document string   `json:"document" doc:"The document that holds the words, of an issue or a project."`
	Version  *int     `json:"version" minimum:"1" maximum:"2147483647" doc:"The version of the document that the page draws, where it draws a past one: without it, the latest. With the ask_id of a decision block, the block is read at that version of its document."`
	Words    []string `json:"words" required:"true" doc:"1 to 20 selections, each of at most 500 characters. An empty one does not count."`
}

// DefinitionList is the newest of a person's definitions, and how many the person has.
type DefinitionList struct {
	Items []Definition `json:"items"`
	Total int          `json:"total"`
}

// Definition is one definition as its person reads it. It is defining until the model finishes, then defined or failed.
type Definition struct {
	ID          string                      `json:"id"`
	Person      string                      `json:"person"`
	AskID       *string                     `json:"ask_id"`
	ArtifactID  *string                     `json:"artifact_id"`
	Version     *int                        `json:"version"`
	Words       []string                    `json:"words"`
	Inputs      []string                    `json:"inputs" doc:"What of the record the model read."`
	State       string                      `json:"state,omitempty" enum:"defining,defined,failed"`
	Definitions []DefinitionMeaning         `json:"definitions"`
	Failure     string                      `json:"failure,omitempty"`
	Agent       DefinitionAgent             `json:"agent"`
	Calls       []dispatchwire.ReviewerCall `json:"calls"`
	CreatedAt   time.Time                   `json:"created_at"`
}

// DefinitionMeaning is what one selection means where the text uses it, and the links of the record to the
// place that defines it.
type DefinitionMeaning struct {
	Words   string   `json:"words"`
	Meaning string   `json:"meaning"`
	Links   []string `json:"links"`
}

// DefinitionAgent is the side question to the session that asked the question, and its answer.
type DefinitionAgent struct {
	State      string     `json:"state" doc:"none, waiting, answered or unanswered."`
	Session    string     `json:"session,omitempty"`
	Question   string     `json:"question,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	Until      *time.Time `json:"until,omitempty" doc:"When the wait for the answer ends."`
}
