package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/google/uuid"
)

func TestBuildTargetReportsCrossTheCIIntake(t *testing.T) {
	t.Parallel()
	r := newBackfillRig(t, time.Now().UTC())
	r.startIntake()
	ctx := t.Context()
	const number, push = 17, 1
	const target = "//pkg:example_test"
	staging := mergebot.Staging{
		Repo: backfillRepo, ID: uuid.Must(uuid.NewV7()), SHA: backfillSHA(1), BaseSHA: backfillSHA(2), Tester: mergebot.TesterBuild,
		Members: []mergebot.Member{{Number: number, Head: backfillSHA(3)}},
	}
	members := fmt.Sprintf(`[{"number":%d,"head":%q}]`, number, staging.Members[0].Head)
	r.exec(`insert into merge_bot_stagings (repo,id,group_id,base_sha,members,sha,tree,commits,started_at,tester)
values ($1,$2,$2,$3,$4::jsonb,$5,$5,'[]',clock_timestamp(),'build')`, staging.Repo, staging.ID, staging.BaseSHA, members, staging.SHA)
	r.exec(`insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,intended_at,sent_at)
values ($1,$2,$3,'automation/merge-bot-build/test/1','first',clock_timestamp(),clock_timestamp())`, staging.Repo, staging.ID, push)

	run := fmt.Sprintf("%s/%d", staging.ID, push)
	cases := make([]map[string]string, 18000)
	for i := range cases {
		cases[i] = map[string]string{"name": fmt.Sprintf("Test%d%s", i, strings.Repeat("Case", 15)), "status": "PASSED"}
	}
	caseJSON, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	report := []byte(fmt.Sprintf(`{"run":%q,"commit":%q,"reports":[{"target":%q,"result":"PASSED","cached":false,"external":false,"cases":%s,"members":%s}],"selection":{"commit":%q,"base":%q,"reached":[%q],"universe":[%q],"not_selected":[],"members":%s}}`,
		run, staging.SHA, target, caseJSON, members, staging.SHA, staging.BaseSHA, target, target, members))
	client, err := envoybustest.Connect([]string{r.natsURL}, envoybustest.WithName("build-target-reports-proof"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	before, err := r.js.StreamInfo(consumernames.NotificationStream)
	if err != nil {
		t.Fatal(err)
	}
	publisher := &lanerepair.Publisher{Bus: client}
	if err := publisher.PublishBuildTargetReports(ctx, staging.Repo, run, staging.SHA, report); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.StreamInfo(consumernames.NotificationStream)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.LastSeq <= before.State.LastSeq+1 {
		t.Fatalf("the %d-byte report was not split across messages: before=%d after=%d", len(report), before.State.LastSeq, after.State.LastSeq)
	}
	r.awaitCIAck(consumernames.NotificationStream, cievidence.NotificationsDurable, after.State.LastSeq)
	records := mergebotstore.New(r.db.Pool)
	if proof, err := records.GroupTargetReports(ctx, staging, push); err != nil || proof != nil {
		t.Fatalf("the delivered batch is readable before the run is accepted: proof=%v error=%v", proof, err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(report))
	if err := records.AppendBuildEvent(ctx, mergebot.BuildEvent{
		Repo: staging.Repo, Staging: staging.ID, Push: push, Kind: mergebot.BuildResult, Result: "passed", Bound: true, TargetReportsDigest: digest,
		At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	proof, err := records.GroupTargetReports(ctx, staging, push)
	if err != nil || proof == nil {
		t.Fatalf("the accepted exact run has no proof after the intake acknowledged its messages: %v", err)
	}
	if selected, passed := proof.Proves(number, staging.Members[0].Head, mergebot.GroupTargetCheck{Target: target, Test: cases[len(cases)-1]["name"]}); !selected || !passed {
		t.Fatalf("the last case in the delivered report gave selected=%t passed=%t, want both true", selected, passed)
	}
}
