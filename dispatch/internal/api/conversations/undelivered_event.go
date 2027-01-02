package conversations

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

func readUndeliveredEvent(ctx context.Context, tx pgx.Tx, eventID int64) (UndeliveredEvent, error) {
	var event UndeliveredEvent
	document := &event.Document
	err := tx.QueryRow(ctx, `
		select e.type, e.issue_key, e.artifact_id::text, coalesce(e.payload ->> 'id', ''), e.created_at, now(),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false), e.payload, `+access.AnyLimitedMemberSQL+`
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		where e.id = $1
	`, eventID).Scan(&event.EventType, &event.IssueKey, &event.ArtifactID, &event.PostID, &event.WrittenAt, &event.Stopped,
		&document.Id, &document.IssueKey, &document.Project, &document.Session, &document.Slug, &document.Kind, &document.Primary,
		&event.Payload, &event.limited)
	return event, err
}

const undeliveredReferenceUnits = 4096

type UndeliveredEvent struct {
	EventType  string              `json:"-" dispatch:"private"`
	IssueKey   *string             `json:"-" dispatch:"private"`
	ArtifactID *string             `json:"-" dispatch:"private"`
	PostID     string              `json:"-" dispatch:"private"`
	WrittenAt  time.Time           `json:"-" dispatch:"private"`
	Stopped    time.Time           `json:"-" dispatch:"private"`
	Document   undeliveredDocument `json:"-" dispatch:"private"`
	Payload    json.RawMessage     `json:"-" dispatch:"private"`
	limited    bool
}

type undeliveredDocument struct {
	Id       *string `json:"-" dispatch:"private"`
	IssueKey *string `json:"-" dispatch:"private"`
	Project  string  `json:"-" dispatch:"private"`
	Session  *string `json:"-" dispatch:"private"`
	Slug     string  `json:"-" dispatch:"private"`
	Kind     string  `json:"-" dispatch:"private"`
	Primary  bool    `json:"-" dispatch:"private"`
}

// project is that of the issue or document that the event is on, and empty where it is of none.
func (e UndeliveredEvent) Project() string {
	if issueKey, _ := e.Owner(); issueKey != nil {
		return core.LegionProjectOf(*issueKey)
	}
	return e.Document.Project
}

// tellsOfAnotherProject says whether the event tells its owner of an issue of another project. A key
// that names no project counts as one.
func (e UndeliveredEvent) TellsOfAnotherProject() bool {
	payload, err := model.DecodeEventPayload(e.EventType, e.Payload)
	if err != nil {
		payload = model.UndecodedEventPayload(e.Payload)
	}
	second, told := model.SecondIssue(model.Event{Type: e.EventType, Payload: payload})
	project, ok := contracts.IssueProject(second)
	return told && (!ok || project != e.Project())
}

func (e UndeliveredEvent) Owner() (issueKey, artifactID *string) {
	switch {
	case e.IssueKey != nil:
		return e.IssueKey, nil
	case e.ArtifactID != nil && e.Document.IssueKey != nil:
		return e.Document.IssueKey, nil
	}
	return nil, e.ArtifactID
}

func (e UndeliveredEvent) Name() string {
	about, isDocument := e.reference()
	switch _, artifactID := e.Owner(); {
	case about == "":
		about = "this issue"
		if artifactID != nil {
			about = "this document"
		}
		// The last comma closes the aside, since the sentence goes on after the name.
		about += ", written at " + model.CommentTime(e.WrittenAt) + ","
	case text.Units16(about) > undeliveredReferenceUnits && e.Document.Id != nil:
		about = "the document with id " + *e.Document.Id
	case isDocument:
		// The page can show a document's reference as its issue's title.
		about = "the document " + about
	}
	return fmt.Sprintf("`%s` about %s", e.EventType, about)
}

func (e UndeliveredEvent) reference() (reference string, isDocument bool) {
	document := ""
	if e.Document.Slug != "" {
		document = refs.ArtifactRef(e.Document.IssueKey, e.Document.Project, e.Document.Session, e.Document.Slug, e.Document.Kind, e.Document.Primary)
	}
	post := ""
	if kind := DispatchPostKind(e.EventType); kind != "" && e.PostID != "" {
		post = "/" + kind + "/" + e.PostID
	}
	switch {
	case post != "" && e.IssueKey != nil:
		return "dispatch://" + *e.IssueKey + post, false
	case post != "" && document != "" && e.Document.IssueKey == nil:
		return document + post, false
	}
	return document, document != ""
}

func DispatchPostKind(eventType string) string {
	switch prefix, _, _ := strings.Cut(eventType, "."); prefix {
	case "ask", "comment", "message":
		return prefix
	case "suggestion":
		return "comment"
	}
	return ""
}
