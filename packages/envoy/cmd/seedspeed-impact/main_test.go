package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestImpactCommandBuildAndWriteProbeReports(t *testing.T) {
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
	var role string
	err = conn.QueryRow(t.Context(), `select current_user`).Scan(&role)
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), []string{"build", "--reader-role", role}, dsn, &stdout, &stderr); status != 0 {
		t.Fatalf("build exit=%d stderr=%s", status, stderr.String())
	}
	var built store.ImpactBuildReport
	if err := json.Unmarshal(stdout.Bytes(), &built); err != nil {
		t.Fatal(err)
	}
	if built.Stage != "impact-built" || built.Rows <= 0 || built.SourceItems != 5 || built.TableBytes <= 0 || built.IndexBytes <= 0 || built.ElapsedMS <= 0 {
		t.Fatalf("build report: %+v", built)
	}
	// The one report keeps O5's fields above and adds O5b's extras beside them.
	var withExtra store.ImpactO5bBuildReport
	if err := json.Unmarshal(stdout.Bytes(), &withExtra); err != nil {
		t.Fatal(err)
	}
	extra := withExtra.O5bExtra
	if withExtra.ImpactBuildReport != built || len(extra.Objects) != 11 || len(extra.Triggers) != 2 || len(extra.Functions) != 2 ||
		extra.UnpostedRows != 0 || extra.ElapsedMS <= 0 {
		t.Fatalf("O5b build report: %+v", withExtra)
	}
	for _, object := range extra.Objects {
		if object.Kind == "index" && object.Bytes <= 0 {
			t.Fatalf("unmeasured O5b index: %+v", object)
		}
	}
	t.Logf("actual build: %s", stdout.String())
	stdout.Reset()
	stderr.Reset()
	if status := run(t.Context(), []string{"probe-writes"}, dsn, &stdout, &stderr); status != 0 {
		t.Fatalf("probe exit=%d stderr=%s", status, stderr.String())
	}
	var probes store.ImpactWriteReport
	if err := json.Unmarshal(stdout.Bytes(), &probes); err != nil {
		t.Fatal(err)
	}
	if probes.Stage != "impact-write-probes" || !probes.Rollback || probes.SourceTextChanged || len(probes.Kinds) != 5 {
		t.Fatalf("probe report: %+v", probes)
	}
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		probe, ok := probes.Kinds[kind]
		if !ok || probe.Inserted < 1 || probe.Updated < 1 || probe.Deleted < 1 || probe.ElapsedMS <= 0 || probe.Lexemes < 2 {
			t.Fatalf("unmeasured %s probe: %+v", kind, probe)
		}
	}
	t.Logf("actual rollback probes: %s", stdout.String())
	var left int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from o5_impact_postings where lexeme in ('o5writeprobe','o5writeprobetwo')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatal("command left rollback probe postings behind")
	}
}

func TestImpactCommandRejectsUnsafeArgumentsWithoutEchoingSecrets(t *testing.T) {
	t.Parallel()
	secret := (&url.URL{Scheme: "postgres", User: url.UserPassword("reader", "private-password"), Host: "invalid.example", Path: "/database"}).String()
	for _, args := range [][]string{nil, {secret}, {"build"}, {"build", "--reader-role", `reader;drop table issues`}, {"build", "--reader-role", strings.Repeat("a", 64)}, {"build", "--unknown", secret}, {"probe-writes", secret}} {
		var stdout, stderr bytes.Buffer
		if status := run(t.Context(), args, secret, &stdout, &stderr); status != 2 {
			t.Fatalf("invalid arguments exit=%d, want2", status)
		}
		if stdout.Len() != 0 || strings.Contains(stderr.String(), secret) || strings.Contains(stderr.String(), "private-password") {
			t.Fatal("refusal exposed a secret argument")
		}
	}
}
