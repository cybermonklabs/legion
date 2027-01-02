package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/backoff"
)

// PostNoticeComment sends raw queued intent and optional supplementary refusal metadata.
func (c *HTTPClient) PostNoticeComment(ctx context.Context, key, rawBody, idempotencyKey string, refusal *dispatchbody.ArtifactRefusal) error {
	input := struct {
		Body    string                        `json:"body"`
		Actor   actor                         `json:"actor"`
		Refusal *dispatchbody.ArtifactRefusal `json:"artifact_refusal,omitempty"`
	}{Body: rawBody, Actor: c.actor(key), Refusal: refusal}
	return c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/notice-comments", idempotencyKey, input, nil)
}

type IssueAssigneeMessenger interface {
	PostIssueMessageForAssignee(ctx context.Context, key, body, idempotencyKey string) error
}

func (c *HTTPClient) PostIssueMessageForAssignee(ctx context.Context, key, body, idempotencyKey string) error {
	input := struct {
		Body           string `json:"body"`
		Actor          actor  `json:"actor"`
		NotifyAssignee bool   `json:"notify_assignee"`
	}{Body: body, Actor: c.actor(key), NotifyAssignee: true}
	var answer struct {
		NotifyAssignee bool `json:"notify_assignee"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/messages", idempotencyKey, input, &answer); err != nil {
		return err
	}
	if !answer.NotifyAssignee {
		return errors.New("Dispatch did not confirm delivery to the issue's assignee or project default")
	}
	return nil
}

type IssueQuestionWriter interface {
	PostIssueQuestion(ctx context.Context, key, question, idempotencyKey string) error
}

func (c *HTTPClient) PostIssueQuestion(ctx context.Context, key, question, idempotencyKey string) error {
	input := struct {
		Kind     string `json:"kind"`
		Question string `json:"question"`
		Actor    actor  `json:"actor"`
	}{Kind: "question", Question: question, Actor: c.actor(key)}
	var answer struct {
		ID              string `json:"id"`
		WaitingOnPerson string `json:"waiting_on_person"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/asks", idempotencyKey, input, &answer); err != nil {
		return err
	}
	if answer.ID == "" || answer.WaitingOnPerson == "" {
		return errors.New("Dispatch did not confirm a question for the issue's accountable person")
	}
	return nil
}

type ProjectUpgradeQuestionWriter interface {
	PostProjectUpgradeQuestion(ctx context.Context, project, body, idempotencyKey string) error
}

const projectUpgradeAskBlock = "legion-merge-read-upgrade"

var errProjectUpgradeAskUnconfirmed = errors.New("Dispatch saved the project document but could not confirm the project upgrade question")

func (c *HTTPClient) PostProjectUpgradeQuestion(ctx context.Context, project, body, idempotencyKey string) error {
	input := artifactUpload{
		Name:         "legion-merge-read-upgrade-20261228153512.md",
		Content:      ":::ask{#" + projectUpgradeAskBlock + "}\n" + body + "\n:::\n",
		Actor:        c.actor(project),
		Precondition: &uploadPrecondition{Document: dispatchbody.AbsentDocument},
	}
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/projects/"+url.PathEscape(project)+"/artifacts", idempotencyKey, input, &answer); err != nil {
		if refusal, permanent := PermanentRefusal(err); permanent &&
			refusal.Status == http.StatusConflict && refusal.Code == preconditionFailed {
			return fmt.Errorf("the project upgrade question was not delivered because this Dispatch server does not support the create-if-absent precondition: %w", err)
		}
		return err
	}
	if answer.Artifact.ID == "" {
		return errors.New("Dispatch did not confirm the project document holding the upgrade question")
	}
	return c.confirmProjectUpgradeQuestion(ctx, answer.Artifact.ID)
}

func (c *HTTPClient) confirmProjectUpgradeQuestion(ctx context.Context, artifactID string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	path := "/api/v2/artifacts/" + url.PathEscape(artifactID) + "?include=text"
	type askState struct {
		Block      string `json:"block_id"`
		State      string `json:"state"`
		CopiedFrom string `json:"copied_from"`
	}
	for {
		var read struct {
			Asks []askState `json:"asks"`
		}
		if err := c.request(ctx, http.MethodGet, path, nil, &read); err != nil {
			return fmt.Errorf("%w: %v", errProjectUpgradeAskUnconfirmed, err)
		}
		index := slices.IndexFunc(read.Asks, func(ask askState) bool {
			return ask.Block == projectUpgradeAskBlock && ask.CopiedFrom == ""
		})
		if index == -1 {
			return errProjectUpgradeAskUnconfirmed
		}
		switch read.Asks[index].State {
		case "open", "answered", "resolved":
			return nil
		}
		if err := backoff.Sleep(ctx, 500*time.Millisecond); err != nil {
			return errProjectUpgradeAskUnconfirmed
		}
	}
}
