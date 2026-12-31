package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/stretchr/testify/require"
)

func requireOnlyReadReason(t *testing.T, err error, reason string, msgAndArgs ...any) {
	t.Helper()
	require.Error(t, err, msgAndArgs...)
	for _, line := range strings.Split(err.Error(), "\n") {
		if job, rest, cut := strings.Cut(line, ": "); cut && strings.HasPrefix(job, "reconcile job ") {
			line = rest
		}
		require.Equal(t, reason, line, msgAndArgs...)
	}
}

type readReasonArm struct {
	name    string
	central func(*testing.T, ...string) []byte
	denied  bool
	reason  string
}

var centralReadReasonArms = []readReasonArm{
	{"cut-body", truncatedCentralIndexBody, false, "index-partial"},
	{"malformed-entry", malformedCentralIndexBody, false, "index-partial"},
	{"unreadable", centralIndexBody, true, "index-unreadable"},
}

func newReadReasonRig(t *testing.T, west []byte, arm readReasonArm) (*unionRig, string) {
	t.Helper()
	rig := newUnionRig(t, west, arm.central(t))
	rig.mu.Lock()
	rig.denied[receiptCenter] = arm.denied
	rig.mu.Unlock()
	return rig, "us-central1: " + arm.reason + ": gs://" + receiptCenter + "/" + rig.indexName
}

func (rig *unionRig) makeDue() {
	rig.t.Helper()
	if _, err := rig.db.Exec(rig.t.Context(), `update codegraph_chains set due_version = covered_version + 1 where chain_id = $1`, rig.chain); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *unionRig) startedBuild() (codegraphsched.JobRequest, bool) {
	rig.t.Helper()
	var request codegraphsched.JobRequest
	err := rig.db.QueryRow(rig.t.Context(), `select request from codegraph_runs where test and chain_id = $1 and kind in ('full', 'update')
		order by run_sequence desc limit 1`, rig.chain).Scan(&request)
	return request, err == nil
}

func TestCodegraphSchedulerStartReportsAnotherRegionsReadReasonAndStillStarts(t *testing.T) {
	t.Parallel()
	for _, arm := range centralReadReasonArms {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig, reason := newReadReasonRig(t, westIndexBody(t), arm)
			rig.makeDue()
			if err := rig.scheduler.Tick(t.Context()); err == nil || !strings.Contains(err.Error(), reason) {
				t.Errorf("Tick = %v; want the typed reason %q", err, reason)
			}
			request, started := rig.startedBuild()
			if !started || request.Kind != codegraphsched.KindUpdate || request.Predecessor != receiptGenWest {
				t.Errorf("the due chain started %v (%s from %q); want an update from West's %s", started, request.Kind, request.Predecessor, receiptGenWest)
			}
		})
	}
}

func TestCodegraphSchedulerStartReportsAReadReasonBesideAMissingIndex(t *testing.T) {
	t.Parallel()
	for _, arm := range centralReadReasonArms {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig, reason := newReadReasonRig(t, nil, arm)
			rig.makeDue()
			err := rig.scheduler.Tick(t.Context())
			if err == nil || !strings.Contains(err.Error(), "initialized regional index missing in [us-west1]") || !strings.Contains(err.Error(), reason) {
				t.Errorf("Tick = %v; want West's missing index and Central's typed reason %q", err, reason)
			}
			if request, started := rig.startedBuild(); started {
				t.Errorf("the chain started %s from %q while West's initialized index is missing", request.Kind, request.Predecessor)
			}
		})
	}
}

func TestCodegraphSchedulerHistoryIncidentKeepsAnotherRegionsReadReason(t *testing.T) {
	t.Parallel()
	unissued := unionIndexBody(t, nil,
		unionEntry(unionOldGeneration, unionOldCommit, unionOldSequence, false),
		unionEntry(receiptGenWest, receiptCommit, unionWestSequence+2, false))
	for _, pass := range []string{"repair", "start"} {
		for _, arm := range centralReadReasonArms {
			t.Run(pass+"/"+arm.name, func(t *testing.T) {
				t.Parallel()
				rig, reason := newReadReasonRig(t, unissued, arm)
				var err error
				if pass == "repair" {
					err = rig.scheduler.Repair(t.Context())
				} else {
					rig.makeDue()
					err = rig.scheduler.Tick(t.Context())
				}
				if err == nil || !strings.Contains(err.Error(), "sequence-history-lost") || !strings.Contains(err.Error(), reason) {
					t.Errorf("%s = %v; want the sequence-history-lost incident and Central's typed reason %q", pass, err, reason)
				}
				if request, started := rig.startedBuild(); started {
					t.Errorf("the halted chain started %s from %q", request.Kind, request.Predecessor)
				}
			})
		}
	}
}
