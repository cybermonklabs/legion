package main

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	seededRepo   = "acme/seeded-widgets"
	provedByCI   = ":::check{#unit negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\nThe unit tests pass at the head.\n:::\n"
	provedByHand = ":::check{#unit negative_control=\"A head whose unit run failed.\"}\nThe unit tests pass at the head.\n:::\n"
)

type seededHead struct {
	issue, sha string
	number     int
}

func (h seededHead) keys() string {
	return "$KV." + bus.CIStateBucket + ".*.*.pr" + cievidence.Segment(fmt.Sprint(h.number)) + "." + cievidence.Segment(h.sha)
}

func seedRow(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatalf("seed a row: %v\n%s", err, statement)
	}
}

func seedOpenHead(t *testing.T, database *store.Store, n int) seededHead {
	t.Helper()
	head := seededHead{issue: fmt.Sprintf("SEED-%d", n), number: 7100 + n, sha: fmt.Sprintf("%040x", 0x5eed00+n)}
	seedRow(t, database, `insert into projects (key, name, default_assignee) values ('SEED', 'Seeded heads', 'alice') on conflict do nothing`)
	seedRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SEED', $2, 'A seeded head', '{"kind":"user","id":"alice"}', 'U')`, head.issue, n)
	seedRow(t, database, `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, $2, $3, 'open', $4)`,
		seededRepo, head.number, head.sha, head.issue)
	return head
}

func seedVerification(t *testing.T, database *store.Store, issue, text string) {
	t.Helper()
	tree, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse the Verification document of %s: %v", issue, err)
	}
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the Verification document of %s: %v", issue, err)
	}
	seedRow(t, database, `with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'SEED', 'verification-md', 'verification.md', 'doc', '{"kind":"user","id":"alice"}') returning id
		)
		insert into doc_updates (artifact_id, version, update) select id, 1, $2 from document`,
		issue, crdt.EncodeStateAsUpdateV1(document, nil))
}

// TestAWorkerAloneReadsTheCIBucketForASeededHead: rows alone make the check states settler of a
// process with the worker role and no GitHub App key read the CI bucket for a head, seen at the hub
// as a watch of that head's keys. The controls are a head whose check no CI job proves, and one head
// before its issue holds a check and then before a mark of the issue is due: none is read.
func TestAWorkerAloneReadsTheCIBucketForASeededHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	if err := bustest.Provision(bustest.Connect(t, natsURL), 1); err != nil {
		t.Fatalf("make the buckets: %v", err)
	}
	creates := testnats.FollowConsumerCreates(t, testnats.Connect(t, natsURL), "KV_"+bus.CIStateBucket)
	seeded, late, byHand := seedOpenHead(t, database, 1), seedOpenHead(t, database, 2), seedOpenHead(t, database, 3)
	seedVerification(t, database, seeded.issue, provedByCI)
	seedVerification(t, database, byHand.issue, provedByHand)

	p := startDispatchProcessWith(t, database.Pool.Config().ConnString(),
		dispatchOptions{NATSURL: natsURL, Env: map[string]string{"DISPATCH_ROLES": "worker"}})
	p.waitHealthy(t)

	var watched []string
	isRead := func(head seededHead) bool {
		for _, create := range creates.Take(t) {
			watched = append(watched, create.FilterSubject)
		}
		return slices.Contains(watched, head.keys())
	}
	awaitRead := func(head seededHead) {
		t.Helper()
		testwait.Until(t, "a watch of "+head.keys(), func() (withOutput[[]string], bool) {
			read := isRead(head)
			return readWith(watched, p.Output), read
		})
	}
	awaitSettled := func(heads ...seededHead) {
		t.Helper()
		for _, head := range heads {
			testwait.Until(t, "no mark of "+head.issue+" to be left", func() (withOutput[int], bool) {
				var marks int
				if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from check_states_owed where issue_key = $1`, head.issue).Scan(&marks); err != nil {
					t.Fatalf("count the marks of %s: %v", head.issue, err)
				}
				return readWith(marks, p.Output), marks == 0
			})
		}
	}
	wantUnread := func(when string, heads ...seededHead) {
		t.Helper()
		for _, head := range heads {
			if isRead(head) {
				t.Fatalf("%s: the worker watched %s, among %q", when, head.keys(), watched)
			}
		}
		t.Logf("%s: the watches the hub saw are %q", when, watched)
	}

	awaitRead(seeded)
	p.awaitLog(t, "the CI record watch attached and marked every issue with an open head")
	testwait.Until(t, "the CI intake to bind, after it marked every issue with an open head", func() (withOutput[string], bool) {
		metrics := p.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
		return readWith("", p.Output), bytes.Contains(metrics, []byte("\nenvoy_dispatch_ci_intake_bound 1\n"))
	})
	awaitSettled(late, byHand)
	wantUnread("settled with no check that CI proves", late, byHand)

	seedVerification(t, database, late.issue, provedByCI)
	seedRow(t, database, `select check_states_owe($1)`, byHand.issue)
	awaitSettled(byHand)
	wantUnread("after a pass with the check's rows there and no mark of the issue", late, byHand)

	seedRow(t, database, `select check_states_owe($1)`, late.issue)
	awaitRead(late)
}
