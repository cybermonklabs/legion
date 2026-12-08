package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestImpactO5cTriggerWriteProbe(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee) values('MEAS','Measurements','reader@example.invalid')`,
		`insert into issues(key,project_key,number,title,created_by,rank)
		 values('MEAS-1','MEAS',1,'alpha beta gamma','{"kind":"user","id":"reader"}','0001')`,
		`insert into artifacts(id,project_key,slug,name,kind,created_by)
		 values('00000000-0000-4000-8000-000000000001','MEAS','notes','notes.md','doc','{"kind":"user","id":"reader"}')`,
		`insert into artifact_versions(artifact_id,number,markdown,authors)
		 values('00000000-0000-4000-8000-000000000001',1,'alpha beta gamma','[]')`,
		`insert into comments(issue_key,author,body) values('MEAS-1','{"kind":"user","id":"reader"}','alpha beta gamma')`,
		`insert into asks(issue_key,author,question) values('MEAS-1','{"kind":"user","id":"reader"}','alpha beta gamma')`,
		`insert into messages(issue_key,author,body) values('MEAS-1','{"kind":"user","id":"reader"}','alpha beta gamma')`,
	} {
		if _, err := db.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RefillSearchItems(t.Context(), events.NewHorizon(db.Pool)); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dsn := conn.Conn().Config().ConnString()
	if _, err := store.BuildImpactO5bPostings(t.Context(), conn.Conn()); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	conn.Release()
	fingerprint := func() string {
		var value string
		if err := db.Pool.QueryRow(t.Context(), `select
		 (select md5(string_agg(row(kind,id,search)::text,',' order by kind,id)) from search_items) ||
		 (select md5(string_agg(row(kind,item,lexeme,impact)::text,',' order by kind,item,lexeme)) from o5_impact_postings)`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := fingerprint()
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), []string{"probe-writes", "--with-trigger"}, dsn, &stdout, &stderr); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	var report store.ImpactTriggerWriteReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Stage != "impact-trigger-write-probes" || report.Trigger != "o5b_postings_upkeep" ||
		!report.Rollback || !report.SourceVectorChanged || report.SourceTextChanged || len(report.Kinds) != 5 {
		t.Fatalf("trigger report: %+v", report)
	}
	for kind, sample := range report.Kinds {
		if sample.Inserted != 2 || sample.Deleted != 1 || sample.Updated == 0 || sample.ElapsedMS <= 0 {
			t.Fatalf("%s probe: %+v", kind, sample)
		}
	}
	if after := fingerprint(); after != before {
		t.Fatalf("probe was not rolled back: %s != %s", after, before)
	}
	if _, err := db.Pool.Exec(t.Context(), `alter table search_items disable trigger o5b_postings_upkeep`); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run(t.Context(), []string{"probe-writes", "--with-trigger"}, dsn, &stdout, &stderr); status != 1 || stdout.Len() != 0 {
		t.Fatalf("disabled trigger: exit %d stdout %s stderr %s", status, stdout.String(), stderr.String())
	}
}

func TestImpactO5cBuildRejectsTriggerProbeFlag(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), []string{"build", "--reader-role", "reader", "--with-trigger"}, "not-used", &stdout, &stderr); status != 2 || stdout.Len() != 0 {
		t.Fatalf("exit %d stdout %s stderr %s", status, stdout.String(), stderr.String())
	}
}
