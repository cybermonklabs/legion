//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (rig *PrivateProjectRig) CascadeBelow(t *testing.T, name string) (apitest.CascadeFamily, apitest.CascadeTitles) {
	t.Helper()
	titles := apitest.CascadeTitles{Secret: name + ", the private child", Far: name + ", the public grandchild"}
	own := rig.Issue(t, apitest.BrokerTestProject, name+", the issue", nil)
	secret := rig.Issue(t, apitest.PrivateTestProject, titles.Secret, map[string]any{"parent": own})
	far := rig.Issue(t, "PUB", titles.Far, map[string]any{"parent": secret})
	return apitest.CascadeFamily{Own: own, Secret: secret, Far: far}, titles
}

func (rig *PrivateProjectRig) CascadeIssue(t *testing.T, key string) model.Issue {
	t.Helper()
	read := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+key, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, read)
}

func (rig *PrivateProjectRig) CascadeStatus(t *testing.T, key string) string {
	t.Helper()
	return rig.CascadeIssue(t, key).Status
}
