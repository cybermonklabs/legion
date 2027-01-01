//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestSingleNodeRelayControlLive(t *testing.T) {
	fixtureenv.Live(t)
	singleNodeVerdict(t, "relay-control")
	singleNodeTestInputs(t, "relay-control")
	s := startSingleNodeServices(t, true)
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip("relay-control UNKNOWN: LEGION_TEST_PG_DSN is missing for the isolated Dispatch database")
	}
	const owner, repository, branch = "acme", "relay-probe", "legion/relay-control"
	hub := githubtest.NewHub(t, githubtest.HubSpec{
		CI: true, Installations: map[string]int64{owner: 77},
		Apps: []githubtest.HubApp{{Slug: deliveryImplementApp, ID: 1}, {Slug: deliveryReviewApp, ID: 2}},
	})
	for _, endpoint := range []string{s.listenerURL, s.natsURL} {
		u, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		hub.AllowDirect(u.Hostname())
	}
	hub.SetWebhook(s.webhookURL, s.webhookSecret)
	r := &deliveryRig{t: t, hub: hub, repository: owner + "/" + repository,
		envoyToken: s.envoyToken, webhookSecret: s.webhookSecret, evidence: singleNodeEvidence(t),
		secretFiles: []string{hub.AppKeyFile(deliveryImplementApp), hub.AppKeyFile(deliveryReviewApp), s.accountFile}}
	r.githubClient = r.githubHTTPClient()
	r.env = append(fixtureenv.Isolated(t.TempDir()), hub.Env()...)
	r.env = append(r.env, "GIT_ALLOW_PROTOCOL=file:https", "ALL_PROXY=", "all_proxy=")
	r.repo = hub.Repository(owner, repository, "main")
	t.Cleanup(r.collectDeliveryEvidence)
	dispatchEnv := append(hub.Env(), singleNodeDispatchAppEnv(t, hub)...)
	dispatchEnv = append(dispatchEnv, "ENVOY_URL="+s.listenerURL, "ENVOY_TOKEN="+s.envoyToken,
		"ENVOY_ACCOUNT_TOKEN_FILE="+s.accountFile, "ALL_PROXY=", "all_proxy=")
	r.dispatch = startScratchDispatchOn(t, scratchDispatchOptions{
		root: s.source, binary: singleNodeEnvoyBinary(t, s.source, "dispatch"), natsURL: s.natsURL, env: dispatchEnv,
		log: r.openLog("dispatch.log", nil),
	})
	if os.Getenv("LEGION_E2E_PLANT_GITHUB_REQUEST") == "1" {
		r.plantGitHubRequest()
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if log, err := s.listenerLog(ctx); err != nil {
			t.Errorf("read listener log: %v", err)
		} else {
			r.writeEvidence("logs/listener.log", log)
		}
	}()
	singleNodeRepositoryCleanup(t, r)
	conn := singleNodePostgres(t, r.dispatch.database)
	before, err := s.js.ConsumerInfo("ENVOY_CI_RECEIPTS", "dispatch-ci-receipts")
	if err != nil {
		t.Fatalf("read the dispatch-ci-receipts durable before probing: %v", err)
	}

	t.Log("== relay-control")
	sha := r.repo.Commit(t, branch, map[string]string{"probe.txt": "relay control\n"}, "exercise the CI relay")
	var pull singleNodePull
	if err := singleNodeGitHub(t.Context(), r, http.MethodPost, "/pulls", map[string]string{
		"head": branch, "base": "main", "title": "Check single-node CI delivery",
	}, &pull); err != nil {
		t.Fatal(err)
	}
	if pull.Number < 1 || pull.State != "open" || pull.Head.Ref != branch || pull.Head.SHA != sha {
		t.Fatalf("Hub probe pull request was not open at %s %s: %+v", branch, sha, pull)
	}
	var expected singleNodeRelayExpected
	if err := singleNodeAwait(t.Context(), time.Minute, func(context.Context) error {
		var err error
		expected, err = singleNodeRelayDeliveries(hub.Deliveries(), r.repository, sha)
		return err
	}); err != nil {
		t.Fatalf("Hub Actions deliveries for %s#%d at %s: %v", r.repository, pull.Number, sha, err)
	}
	r.evidenceJSON("relay-expected.json", expected)
	var ledger singleNodeRelayLedger
	if err := singleNodeAwait(t.Context(), 120*time.Second, func(ctx context.Context) error {
		var err error
		ledger, err = singleNodeReadRelayLedger(ctx, conn, r.repository, sha)
		if err != nil {
			return err
		}
		info, err := s.js.ConsumerInfo("ENVOY_CI_RECEIPTS", "dispatch-ci-receipts", nats.Context(ctx))
		if err != nil {
			return err
		}
		ledger.ReceiptAckFloor = info.AckFloor.Stream
		return ledger.matches(expected, before.AckFloor.Stream)
	}); err != nil {
		r.evidenceJSON("relay-applied.json", ledger)
		t.Fatalf("Dispatch to apply the exact suite and workflow deliveries and their receipts: %v", err)
	}
	r.evidenceJSON("relay-applied.json", ledger)
	var settlement []byte
	if err := singleNodeAwait(t.Context(), 120*time.Second, func(ctx context.Context) error {
		logs, err := s.listenerLog(ctx)
		if err != nil {
			return err
		}
		for _, line := range bytes.Split(logs, []byte{'\n'}) {
			var row struct{ Msg, Owner, Repo, Number, SHA string }
			if json.Unmarshal(line, &row) == nil && row.Msg == "checks settlement published" &&
				strings.EqualFold(row.Owner, owner) && strings.EqualFold(row.Repo, repository) &&
				row.Number == strconv.Itoa(pull.Number) && row.SHA == sha {
				settlement = line
				return nil
			}
		}
		return fmt.Errorf("no checks settlement published log for %s#%d at %s", r.repository, pull.Number, sha)
	}); err != nil {
		t.Fatal(err)
	}
	r.writeEvidence("relay-settlement.jsonl", append(settlement, '\n'))
	t.Logf("ok: settlement and CI intake agree on %s#%d at %s", r.repository, pull.Number, sha)
}

func singleNodeDispatchAppEnv(t *testing.T, hub *githubtest.Hub) []string {
	t.Helper()
	key, err := os.ReadFile(hub.AppKeyFile(deliveryImplementApp))
	if err != nil {
		t.Fatalf("read the Hub implement App key for Dispatch: %v", err)
	}
	return []string{
		"DISPATCH_APP_CLIENT_ID=1", "DISPATCH_APP_ID=1", "DISPATCH_APP_SLUG=" + deliveryImplementApp,
		"DISPATCH_APP_PEM_B64=" + base64.StdEncoding.EncodeToString(key),
		"DISPATCH_GITHUB_API_BASE=https://api.github.com", "DISPATCH_VERDICT_APP_ID=2",
		"DISPATCH_DEV_SIGNIN=", "DISPATCH_DEV_SIGNIN_SHARED_KEY=",
	}
}

type singleNodeCIRecord struct {
	ID       int64  `json:"id"`
	SuiteID  int64  `json:"suite_id,omitempty"`
	Attempt  int    `json:"attempt,omitempty"`
	Delivery string `json:"delivery"`
}

type singleNodeRelayExpected struct {
	Suite, Workflow singleNodeCIRecord
	Receipts        uint64
}

func singleNodeRelayDeliveries(deliveries []githubtest.HubDelivery, repo, sha string) (singleNodeRelayExpected, error) {
	var result singleNodeRelayExpected
	for _, d := range deliveries {
		switch d.Event {
		case "check_suite", "check_run", "workflow_run":
		default:
			continue
		}
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(d.Payload, &envelope); err != nil {
			return result, fmt.Errorf("decode Hub delivery %s: %w", d.ID, err)
		}
		var repository struct {
			FullName string `json:"full_name"`
		}
		var item struct {
			ID      int64
			Head    string `json:"head_sha"`
			Status  string
			App     struct{ ID int64 }
			Suite   int64 `json:"check_suite_id"`
			Attempt int   `json:"run_attempt"`
		}
		if err := errors.Join(json.Unmarshal(envelope["repository"], &repository), json.Unmarshal(envelope[d.Event], &item)); err != nil {
			return result, fmt.Errorf("decode Hub delivery %s objects: %w", d.ID, err)
		}
		if !strings.EqualFold(repo, repository.FullName) || sha != item.Head {
			continue
		}
		if d.Status != http.StatusOK || d.Error != "" {
			return result, fmt.Errorf("listener did not accept %s delivery %s: HTTP %d %s", d.Event, d.ID, d.Status, d.Error)
		}
		result.Receipts++
		if d.Action != "completed" || item.Status != "completed" || d.ID == "" || item.ID < 1 {
			continue
		}
		switch {
		case d.Event == "check_suite" && item.App.ID == 15368:
			result.Suite = singleNodeCIRecord{ID: item.ID, Delivery: d.ID}
		case d.Event == "workflow_run" && item.Suite > 0 && item.Attempt > 0:
			result.Workflow = singleNodeCIRecord{ID: item.ID, SuiteID: item.Suite, Attempt: item.Attempt, Delivery: d.ID}
		}
	}
	if result.Suite.ID == 0 || result.Workflow.ID == 0 || result.Receipts < 3 {
		return result, fmt.Errorf("expected a completed Actions check suite, check run, and workflow run for %s at %s; observed %+v", repo, sha, result)
	}
	return result, nil
}

type singleNodeRelayLedger struct {
	Suites          []singleNodeCIRecord `json:"suites"`
	Workflows       []singleNodeCIRecord `json:"workflows"`
	ReceiptPosition uint64               `json:"receipt_position"`
	ReceiptAckFloor uint64               `json:"receipt_ack_floor"`
}

func singleNodeReadRelayLedger(ctx context.Context, conn *pgx.Conn, repo, sha string) (singleNodeRelayLedger, error) {
	var doc []byte
	err := conn.QueryRow(ctx, `select jsonb_build_object(
	  'suites', (select jsonb_agg(jsonb_build_object('id', check_suite_id, 'delivery', delivery))
	    from ci_check_suites where lower(repo) = lower($1) and head_sha = $2 and status = 'completed'),
	  'workflows', (select jsonb_agg(jsonb_build_object('id', run_id, 'suite_id', check_suite_id, 'attempt', run_attempt, 'delivery', delivery))
	    from ci_workflow_runs where lower(repo) = lower($1) and head_sha = $2 and status = 'completed'),
	  'receipt_position', (select coalesce(max(last_applied_seq), 0) from ci_event_positions where durable = 'dispatch-ci-receipts'))`, repo, sha).Scan(&doc)
	var ledger singleNodeRelayLedger
	if err == nil {
		err = json.Unmarshal(doc, &ledger)
	}
	return ledger, err
}

func (l singleNodeRelayLedger) matches(expected singleNodeRelayExpected, before uint64) error {
	for _, want := range []struct {
		kind string
		row  singleNodeCIRecord
		seen []singleNodeCIRecord
	}{{"check suite", expected.Suite, l.Suites}, {"workflow run", expected.Workflow, l.Workflows}} {
		found := false
		for _, row := range want.seen {
			found = found || row == want.row
		}
		if !found {
			return fmt.Errorf("Dispatch %s rows %v lack Hub delivery %+v", want.kind, want.seen, want.row)
		}
	}
	if target := before + expected.Receipts; l.ReceiptPosition < target || l.ReceiptAckFloor < target {
		return fmt.Errorf("dispatch-ci-receipts database position %d and consumer ack floor %d, both need %d", l.ReceiptPosition, l.ReceiptAckFloor, target)
	}
	return nil
}

func singleNodePostgres(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatalf("connect to isolated fixture PostgreSQL database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
