//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipherfake/accountsession"
	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_MLFLOW_IAM_URL": TestTheMLflowSettingsMintTheAccountsTokenForTheAudience,
})

// TestTheMLflowSettingsMintTheAccountsTokenForTheAudience: with the four MLflow settings and a
// stand-in IAM Credentials, each MLflow request carries the ID token IAM minted for
// DISPATCH_MLFLOW_ACCOUNT with the audience DISPATCH_MLFLOW_AUDIENCE, and the stand-in is read only
// beside DISPATCH_MLFLOW_URL.
//
//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestTheMLflowSettingsMintTheAccountsTokenForTheAudience(t *testing.T) {
	const account = "reader@example-project.iam.gserviceaccount.com"
	const audience = "000000000000-example.apps.googleusercontent.com"
	rig := accountsession.NewRig(t, "dispatch@example-project.iam.gserviceaccount.com")
	var mu sync.Mutex
	var bearers []string
	mlflow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"runs":[]}`)
	}))
	t.Cleanup(mlflow.Close)
	boot := resolveWith(t, map[string]string{"DISPATCH_MLFLOW_URL": mlflow.URL, "DISPATCH_MLFLOW_GRADE_EXPERIMENT": "7",
		"DISPATCH_MLFLOW_ACCOUNT": account, "DISPATCH_MLFLOW_AUDIENCE": audience, "DISPATCH_TEST_MLFLOW_IAM_URL": rig.IAMURL})
	if boot.ExperimentGrades == nil {
		t.Fatal("with the four MLflow settings the boot config has no grade client")
	}
	if _, err := boot.ExperimentGrades.ExperimentGrades(context.Background(), "alpha-01"); !errors.Is(err, mlflowgrades.RunMissing) {
		t.Fatalf("a read of an experiment with no run answers %v, want RunMissing", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := "Bearer google-id." + account + "." + audience; len(bearers) != 1 || bearers[0] != want {
		t.Errorf("MLflow heard the bearers %q, want one %q", bearers, want)
	}
	refusedWith(t, map[string]string{"DISPATCH_TEST_MLFLOW_IAM_URL": rig.IAMURL}, "DISPATCH_TEST_MLFLOW_IAM_URL is read only beside DISPATCH_MLFLOW_URL")
}
