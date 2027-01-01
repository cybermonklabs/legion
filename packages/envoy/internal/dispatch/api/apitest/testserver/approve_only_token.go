//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type ApproveOnlyVersion struct {
	Prefix, Project string
}

var (
	ApproveV1 = ApproveOnlyVersion{Prefix: "/api/v1", Project: "APO"}
	ApproveV2 = ApproveOnlyVersion{Prefix: "/api/v2", Project: "APT"}
)

var ApproveOnlyVersions = []ApproveOnlyVersion{ApproveV1, ApproveV2}

type ApproveOnlyRig struct {
	*BrokerTokenRig
	Caller      *BrokerCaller
	ApproveOnly string
	Person      string
}

func NewApproveOnlyRig(t *testing.T, serving TestServerOptions) *ApproveOnlyRig {
	t.Helper()
	rig := &ApproveOnlyRig{
		BrokerTokenRig: NewBrokerTokenRigOn(t, serving),
		Caller:         NewBrokerCaller(t),
		ApproveOnly:    "an-approve-only-token",
		Person:         "the-boxs-person-scoped-token",
	}
	rig.Broker.Says(rig.ApproveOnly, apitest.ApproveOnlyAnswer(rig.Caller.Jkt))
	rig.Broker.Says(rig.Person, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	return rig
}

func (rig *ApproveOnlyRig) Send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Caller.Presenting(t, method, path, token, body))
}
