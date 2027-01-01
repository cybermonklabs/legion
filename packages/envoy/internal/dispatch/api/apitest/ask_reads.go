//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type openAsksRead struct {
	SessionID      string `json:"session_id"`
	AsOf           string `json:"as_of"`
	OpenedSince    bool   `json:"opened_since"`
	Count          int    `json:"count"`
	WaitingOnHuman int    `json:"waiting_on_human"`
	WaitingOnAgent int    `json:"waiting_on_agent"`
	Asks           []struct {
		ID           string `json:"id"`
		Question     string `json:"question"`
		Ref          string `json:"ref"`
		HumanReplied bool   `json:"human_replied"`
		Priority     *int   `json:"priority"`
		WaitingOn    string `json:"waiting_on"`
		Owner        struct {
			Issue *struct {
				Key   string `json:"key"`
				Title string `json:"title"`
			} `json:"issue,omitempty"`
			Document *struct {
				Project string `json:"project"`
				Slug    string `json:"slug"`
				Name    string `json:"name"`
			} `json:"document,omitempty"`
		} `json:"owner"`
		LastReply *model.AskLastReply `json:"last_reply"`
	} `json:"asks"`
}

func ListOpenAsks(t *testing.T, handler http.Handler, sessionID string, since string) openAsksRead {
	t.Helper()
	target := "/api/v1/asks/open?author_session=" + url.QueryEscape(sessionID)
	if since != "" {
		target += "&since=" + url.QueryEscape(since)
	}
	response := SessionRequest(t, handler, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[openAsksRead](t, response)
}

func ListProjectOpenAsks(t *testing.T, handler http.Handler, project string) openAsksRead {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project="+url.QueryEscape(project), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list project open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[openAsksRead](t, response)
}
