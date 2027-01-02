//go:build testhooks

package apitest

import (
	"net/http/httptest"
)

type Sender = func(method, path string, body any) *httptest.ResponseRecorder

const (
	SettleFirstSession  = "ses_first_agent_0001"
	SettleSecondSession = "ses_second_agent_002"
	SettleFirstPerson   = "bob"
	SettleSecondPerson  = "carol"
)

type SettleRigIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}
