package ciphertest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

func TestTheRigsServiceOwnedEntryUsesItsRegisteredAccount(t *testing.T) {
	profiles := strings.Replace(rigProfiles, `"name":"RIG_READ",`, `"name":"RIG_READ","requesters":["legion-daemon"],`, 1)
	rig := ciphertest.NewRig(t, ciphertest.WithProfiles(profiles), ciphertest.WithAirlockProxy(""))
	rig.Secrets.Put(policytest.Proxied(policytest.TypeSecret("RIG_APP", "legion-daemon", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	pods := podclient.Pods{T: t, Base: rig.URL, Token: func(account, podUID string) string {
		if podUID == "" {
			return rig.MintAccountToken(t, account, time.Hour)
		}
		return rig.MintAccountPodToken(t, account, podUID, time.Hour)
	}}
	launcher := pods.LogIn("legion-daemon", ciphertest.DaemonAccount)
	pod := pods.Enroll(launcher, "rig-service-pod", "system:serviceaccount:legion:worker")
	asked := pods.Ask(pod, "RIG_READ")
	if asked.State != "granted" || asked.GrantID == nil {
		t.Fatalf("registered service's request = %s: %s", asked.State, asked.Detail)
	}
	status, body := sessionCall(t, rig, pod.EnrollmentID, pod.Key, http.MethodPost, "/v1/grants/"+*asked.GrantID+"/values", nil)
	var released grantRelease
	if status != http.StatusOK || json.Unmarshal(body, &released) != nil || released.Airlock == nil || len(released.Values) != 0 {
		t.Fatalf("service release = %d; want an airlock release with no values", status)
	}
	if status, _ := githubCall(t, proxyClient(t, released.Airlock), http.MethodGet, "https://api.github.test/repos/acme/proofs", released.Airlock.Names["RIG_READ"].Value); status != http.StatusOK {
		t.Fatalf("service's proxied call = %d", status)
	}
	calls := rig.GitHubCalls()
	if calls[len(calls)-1].InstallationID != 1 {
		t.Fatal("service's call used no installation credential")
	}
}
