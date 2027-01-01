//go:build testhooks

package apitest

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const OtherControllerProject = "OTH"

func ControllerAPIPath(project string) string { return "/api/v1/projects/" + project + "/controller" }

func ControllerReadPath(project string) string { return "/api/v2/projects/" + project + "/controller" }

type ControllerAPIRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision"`
}

type ControllerAPIPayload struct {
	model.Issue
	P0Role string `json:"p0_role"`
}

func ControllerIssueBody(project, title string, fields map[string]any) map[string]any {
	body := map[string]any{"project": project, "title": title, "force": true}
	for key, value := range fields {
		body[key] = value
	}
	return body
}

type ControllerP0Case struct {
	Name, Key string
	Body      map[string]any
	Own       *int
	Parent    *string
}

func (c ControllerP0Case) Request() (method, path string) {
	if c.Key == "" {
		return http.MethodPost, "/api/v2/issues"
	}
	return http.MethodPatch, "/api/v2/issues/" + c.Key
}
