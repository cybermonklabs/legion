package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHealthzShowsTheDeleteModeWithoutProjectKeys(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	const (
		localProject    = "SDLOCAL"
		reportedProject = "SDREPORT"
		commit          = "1234567890123456789012345678901234567890"
		pod             = "dispatch-healthz-fixture"
	)
	flagFile := filepath.Join(t.TempDir(), "document-delete")
	if err := os.WriteFile(flagFile, []byte("project:"+localProject+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := auth.SingleSigningKey("healthz-delete-mode-test-key")
	registered, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: commit, SigningKeys: keys.Fingerprints(),
	}, nil)
	if err != nil {
		t.Fatalf("register a reporting pod: %v", err)
	}
	t.Cleanup(func() {
		if err := registered.Deregister(context.Background()); err != nil {
			t.Errorf("deregister the reporting pod: %v", err)
		}
	})
	var reportedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&reportedAt); err != nil {
		t.Fatalf("read the report time: %v", err)
	}
	body, err := json.Marshal(struct {
		ID             string    `json:"id"`
		Pod            string    `json:"pod"`
		DocumentDelete string    `json:"document_delete"`
		At             time.Time `json:"at"`
	}{registered.ID, pod, "project:" + reportedProject, reportedAt})
	if err != nil {
		t.Fatal(err)
	}
	announcer := startup.New(startup.Deps{
		Pool: database.Pool, Commit: commit, PodReports: &startup.PodReportConfig{SigningKeys: keys},
	})
	notice := string(body)
	announcer.NotifyFleetPod(keys.SignFor("dispatch fleet pod report v1", notice) + "." + notice)

	response := httptest.NewRecorder()
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	handler := healthzHandler(database, clock.Real(), deadline, natsHealth{}, nil, nil, commit, announcer, nil, issuers{}, nil, flagFile)
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /healthz returned %d: %s", response.Code, response.Body)
	}
	var seen struct {
		DocumentDelete string `json:"document_delete"`
		FleetPods      []struct {
			Pod            string `json:"pod"`
			Commit         string `json:"commit"`
			DocumentDelete string `json:"document_delete"`
		} `json:"fleet_pods"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	if len(seen.FleetPods) != 1 || seen.FleetPods[0].Pod != pod || seen.FleetPods[0].Commit != commit {
		t.Fatalf("GET /healthz did not include the registered pod and its fresh report: %+v", seen.FleetPods)
	}
	if bytes.Contains(response.Body.Bytes(), []byte(localProject)) {
		t.Error("GET /healthz exposed the configured project key")
	}
	if bytes.Contains(response.Body.Bytes(), []byte(reportedProject)) {
		t.Error("GET /healthz exposed the fleet pod's reported project key")
	}
	if seen.DocumentDelete != "project" || seen.FleetPods[0].DocumentDelete != "project" {
		t.Errorf("GET /healthz returned flag modes %q and %q, want project in both fields",
			seen.DocumentDelete, seen.FleetPods[0].DocumentDelete)
	}
}
