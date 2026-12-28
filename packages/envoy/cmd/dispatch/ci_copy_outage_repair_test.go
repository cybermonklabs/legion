//go:build ciclientproof

package main

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	topologyapply "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	hubtopology "github.com/sjawhar/envoy/topology"
)

const (
	outageOwner        = "acme"
	outageRepoName     = "widgets"
	outageRepo         = outageOwner + "/" + outageRepoName
	outageRepoPath     = "/repos/" + outageRepo
	outageRepoID       = 7001
	outageInstallation = 101
	outageStatusApp    = "4242"
	outageSecret       = "ci-copy-outage-webhook-secret"
	outageCopyAge      = time.Second
	outageReceiptAge   = 5 * time.Minute
	outageRetainedAge  = time.Minute
	outageDispatchUser = "dispatch"
	outageListenerUser = "ci-copy-outage"
	outageRunsSuite    = 82000
	outageRunSuite     = 82002
)

var outageHead = strings.Repeat("c1", 20)

type outageObject struct {
	label, kind, context string
	id                   int64
	conclusion, event    string
}

func (o outageObject) name() string {
	if o.kind == contracts.GithubStatusKind {
		return "status " + o.context
	}
	return fmt.Sprintf("%s %d", o.kind, o.id)
}

type outageRig struct {
	t            *testing.T
	start0       time.Time
	database     *store.Store
	databaseURL  string
	natsURL      string
	dispatchSeed string
	listenerSeed string
	js           nats.JetStreamContext
	admin        *nats.Conn
	binary       string
	env          map[string]string
	base         time.Time
	listener     string
	sent         int
	deliveries   map[string][]string
	down         bool
	during       map[string]bool
}

func newOutageRig(t *testing.T) *outageRig {
	t.Helper()
	r := &outageRig{t: t, start0: time.Now(), database: storetest.Open(t), deliveries: map[string][]string{}, during: map[string]bool{},
		base: time.Now().UTC().Truncate(time.Second).Add(-20 * time.Minute)}
	r.databaseURL = databaseURLOf(t, r.database)
	cieventstest.ActivateLongAgo(t, r.database.Pool)
	r.phase("the database is ready")
	adminSeed, adminKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	r.dispatchSeed, r.listenerSeed = dispatchSeed, listenerSeed
	dispatchGrant, listenerGrant := natsgrant.Dispatch(outageDispatchUser), natsgrant.WebhookListener(outageListenerUser)
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, testnats.NewCalloutKeys(t),
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: dispatchKey, Publish: dispatchGrant.Publish, Subscribe: dispatchGrant.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listenerGrant.Publish, Subscribe: listenerGrant.Subscribe})
	r.natsURL = cluster.Servers[0].URL()
	r.phase("the three-node hub is up")
	bustest.ProvisionURL(t, r.natsURL, 3, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	r.phase("the hub's buckets are provisioned")
	conn, err := testnats.ConnectSeed(t, r.natsURL, adminSeed)
	if err != nil {
		t.Fatalf("connect as the hub's operator: %v", err)
	}
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, hubtopology.Declared())
	if err != nil {
		t.Fatalf("apply the hub's declared topology: %v", err)
	}
	r.phase(fmt.Sprintf("the hub's declared topology is applied: %d changes", len(changes)))
	bustest.ProvisionStream(t, []string{r.natsURL}, testnatsstream.Settings{Environment: testnats.SeedOnly(adminSeed)})
	r.phase("the hub's notification stream is provisioned")
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.js, r.admin = js, conn
	for _, stream := range []string{cievidence.CopiesStream, cievidence.ReceiptsStream} {
		info, err := js.StreamInfo(stream)
		if err != nil || info.Config.Replicas != 3 {
			t.Fatalf("the declared topology made %s %+v (%v), want three replicas", stream, info, err)
		}
	}
	r.env = githubAppEnv(t, "")
	r.env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
	r.env["DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE"] = "none"
	r.env[bus.NkeySeedEnvVar] = r.dispatchSeed
	r.env[bus.ReplicasEnvVar] = "3"
	r.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return r
}

func (r *outageRig) phase(what string) {
	r.t.Logf("%6.1fs: %s", time.Since(r.start0).Seconds(), what)
}

func (r *outageRig) listen() (await func()) {
	r.t.Helper()
	listener := listenertest.Start(r.t, listenertest.Options{NATSURL: r.natsURL, MachineID: outageListenerUser, Token: "ci-copy-outage-listener", Unprovisioned: true, Env: []string{
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + outageSecret, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on", "ENVOY_MERGE_WINDOW_APP_ID=" + outageStatusApp, "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true",
		bus.NkeySeedEnvVar + "=" + r.listenerSeed, bus.ReplicasEnvVar + "=3",
	}})
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("the output of the listener:\n%s", listener.Output.String())
		}
	})
	r.listener = listener.URL
	return func() {
		r.t.Helper()
		testwait.Until(r.t, "the listener to take a ping delivery", func() (string, bool) {
			select {
			case <-listener.Exited:
				r.t.Fatalf("the listener exited during its start:\n%s", listener.Output.String())
			default:
			}
			_, status, answer, err := r.post("ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
			return fmt.Sprintf("%d %s %v", status, answer, err), err == nil && status >= 200 && status <= 299
		})
		r.phase("the listener takes deliveries")
	}
}

func (r *outageRig) post(event string, payload map[string]any) (delivery string, status int, answer string, err error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", 0, "", err
	}
	mac := hmac.New(sha256.New, []byte(outageSecret))
	mac.Write(body)
	r.sent++
	delivery = fmt.Sprintf("ci-copy-outage-%s-%d", event, r.sent)
	request, err := http.NewRequestWithContext(testwait.Context(r.t), http.MethodPost, r.listener+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		return delivery, 0, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", outageStatusApp)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return delivery, 0, "", err
	}
	defer response.Body.Close()
	read, _ := io.ReadAll(response.Body)
	return delivery, response.StatusCode, strings.TrimSpace(string(read)), nil
}

func (r *outageRig) send(o outageObject, final bool) {
	r.t.Helper()
	event, payload := o.kind, map[string]any{
		"repository":   outageRepository(),
		"installation": map[string]any{"id": outageInstallation},
		"sender":       map[string]any{"login": "legion-ci[bot]", "id": 4242, "type": "Bot"},
	}
	object := r.githubObject(o, final)
	switch o.kind {
	case contracts.GithubStatusKind:
		maps.Copy(payload, object)
	case contracts.GithubCheckRun:
		payload["action"], payload["check_run"] = "created", object
		if final {
			payload["action"] = "completed"
		}
	default:
		payload["action"], payload[o.kind] = "completed", object
	}
	delivery, status, answer, err := r.post(event, payload)
	if err != nil || status < 200 || status > 299 {
		r.t.Fatalf("the listener answered %s's %s delivery %d %s (%v), want 2xx", o.label, event, status, answer, err)
	}
	r.deliveries[o.name()] = append(r.deliveries[o.name()], delivery)
	r.during[delivery] = r.down
}

func (r *outageRig) githubObject(o outageObject, final bool) map[string]any {
	started, completed := r.base, r.base.Add(2*time.Minute)
	switch o.kind {
	case contracts.GithubCheckRun:
		run := map[string]any{
			"id": o.id, "name": o.label, "head_sha": outageHead, "status": "in_progress", "conclusion": nil,
			"started_at": outageTime(started), "completed_at": nil, "external_id": "",
			"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", outageRepo, o.id), "app": outageActions(),
			"check_suite":   map[string]any{"id": outageRunsSuite, "head_branch": "feature", "head_sha": outageHead, "created_at": outageTime(started)},
			"output":        map[string]any{"title": o.label, "summary": "", "text": nil, "annotations_count": 0},
			"pull_requests": []any{},
		}
		if final {
			run["status"], run["conclusion"], run["completed_at"] = "completed", o.conclusion, outageTime(completed)
		}
		return run
	case contracts.GithubCheckSuite:
		return map[string]any{
			"id": o.id, "head_sha": outageHead, "head_branch": "feature", "status": "completed", "conclusion": o.conclusion,
			"app": outageActions(), "latest_check_runs_count": 1, "pull_requests": []any{},
			"created_at": outageTime(started), "updated_at": outageTime(completed),
		}
	case contracts.GithubWorkflowRun:
		return map[string]any{
			"id": o.id, "name": "CI", "path": ".github/workflows/ci.yaml", "run_attempt": 1, "check_suite_id": outageRunSuite + 100*(o.id-83001),
			"head_sha": outageHead, "head_branch": "feature", "event": o.event, "status": "completed", "conclusion": o.conclusion,
			"run_started_at": outageTime(started), "updated_at": outageTime(completed), "pull_requests": []any{},
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", outageRepo, o.id),
		}
	case contracts.GithubWorkflowJob:
		return map[string]any{
			"id": o.id, "run_id": 83001, "run_attempt": 1, "name": o.label, "workflow_name": "ci.yaml", "head_sha": outageHead,
			"status": "completed", "conclusion": o.conclusion, "started_at": outageTime(started), "completed_at": outageTime(completed),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/83001/job/%d", outageRepo, o.id),
		}
	default:
		created := r.base.Add(3 * time.Minute)
		return map[string]any{
			"id": o.id, "sha": outageHead, "name": outageRepo, "context": o.context, "state": o.conclusion,
			"description": o.conclusion + " " + o.context, "target_url": "https://ci.example/" + o.context,
			"created_at": outageTime(created), "updated_at": outageTime(created), "branches": []any{}, "commit": map[string]any{"sha": outageHead},
		}
	}
}

func outageTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func outageActions() map[string]any {
	return map[string]any{"id": cieventstest.GitHubActionsApp, "slug": cieventstest.GitHubActionsAppSlug, "name": "GitHub Actions"}
}

func outageRepository() map[string]any {
	return map[string]any{"id": outageRepoID, "name": outageRepoName, "full_name": outageRepo, "owner": map[string]any{"login": outageOwner},
		"default_branch": "main", "private": false}
}

func (r *outageRig) awaitCopiesApplied(what string) {
	r.t.Helper()
	r.awaitDrained("the copy intake to apply "+what, cievidence.CopiesStream, bus.DispatchCIDurable, bus.DispatchCICopiesPosition)
}

func (r *outageRig) awaitDrained(what, stream, durable, position string) {
	r.t.Helper()
	testwait.Until(r.t, what, func() (string, bool) {
		state, err := r.js.StreamInfo(stream)
		if err != nil {
			return err.Error(), false
		}
		info, err := r.js.ConsumerInfo(stream, durable)
		if err != nil {
			return err.Error(), false
		}
		var applied int64
		if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select last_applied_seq from ci_event_positions
			where durable = $1 and worker = 0`, position).Scan(&applied); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s to %d, %s acknowledged to %d with %d pending and %d unacknowledged, position %d",
				stream, state.State.LastSeq, durable, info.AckFloor.Stream, info.NumPending, info.NumAckPending, applied),
			info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= state.State.LastSeq && uint64(applied) >= state.State.LastSeq
	})
}

func (r *outageRig) copyPosition() uint64 {
	r.t.Helper()
	return r.position(bus.DispatchCICopiesPosition)
}

func (r *outageRig) position(durable string) uint64 {
	r.t.Helper()
	var applied int64
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select last_applied_seq from ci_event_positions
		where durable = $1 and worker = 0`, durable).Scan(&applied); err != nil {
		r.t.Fatalf("read %s's position: %v", durable, err)
	}
	return uint64(applied)
}

type outageRow struct {
	found                                    bool
	repo, head, status, conclusion, delivery string
}

func (r *outageRig) row(o outageObject) (outageRow, error) {
	query, args := "", []any{o.id}
	switch o.kind {
	case contracts.GithubCheckRun:
		query = `select repo, head_sha, status, conclusion, delivery from ci_check_runs where check_run_id = $1`
	case contracts.GithubCheckSuite:
		query = `select repo, head_sha, status, conclusion, delivery from ci_check_suites where check_suite_id = $1`
	case contracts.GithubWorkflowRun:
		query = `select repo, head_sha, status, conclusion, delivery from ci_workflow_runs where run_id = $1 and run_attempt = 1`
	case contracts.GithubWorkflowJob:
		query = `select repo, head_sha, status, conclusion, delivery from ci_workflow_jobs where job_id = $1 and run_id = 83001 and run_attempt = 1`
	default:
		query, args = `select repo, head_sha, 'completed', coalesce(state, ''), delivery from ci_commit_statuses
			where repo = $1 and head_sha = $2 and context = $3`, []any{outageRepo, outageHead, o.context}
	}
	var row outageRow
	err := r.database.Pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&row.repo, &row.head, &row.status, &row.conclusion, &row.delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

func (r *outageRig) lastDelivery(o outageObject) string {
	sent := r.deliveries[o.name()]
	if len(sent) == 0 {
		return ""
	}
	return sent[len(sent)-1]
}

func (r *outageRig) awaitRow(o outageObject, repaired bool) {
	r.t.Helper()
	r.awaitRowState(o, "completed", o.conclusion, repaired)
}

func (r *outageRig) awaitRowState(o outageObject, status, conclusion string, repaired bool) {
	r.t.Helper()
	source := "its webhook copy " + r.lastDelivery(o)
	if repaired {
		source = "a repair answer"
	}
	row := testwait.Until(r.t, fmt.Sprintf("the record to hold %s (%s) at %s %s %s from %s", o.label, o.name(), outageHead, status, conclusion, source), func() (outageRow, bool) {
		row, err := r.row(o)
		if err != nil {
			r.t.Fatalf("read %s's row: %v", o.name(), err)
		}
		from := row.delivery == r.lastDelivery(o)
		if repaired {
			from = strings.HasPrefix(row.delivery, "repair:")
		}
		return row, row.found && row.repo == outageRepo && row.head == outageHead && row.status == status && row.conclusion == conclusion && from
	})
	r.t.Logf("the record holds %s (%s) as %s %s from %s", o.label, o.name(), row.status, row.conclusion, row.delivery)
}

func (r *outageRig) setMaxAge(stream string, age time.Duration) {
	r.t.Helper()
	info, err := r.js.StreamInfo(stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = age, min(config.Duplicates, age)
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatalf("shorten %s's MaxAge to %s: %v", stream, age, err)
	}
}

func (r *outageRig) receipts() map[string][]contracts.GitHubCIReceipt {
	r.t.Helper()
	info, err := r.js.StreamInfo(cievidence.ReceiptsStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", cievidence.ReceiptsStream, err)
	}
	if info.State.FirstSeq != 1 {
		r.t.Fatalf("%s holds receipts from %d: a receipt left the stream, which this outage must not reach", cievidence.ReceiptsStream, info.State.FirstSeq)
	}
	receipts := map[string][]contracts.GitHubCIReceipt{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(cievidence.ReceiptsStream, seq)
		if err != nil {
			r.t.Fatalf("read receipt %d: %v", seq, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			r.t.Fatalf("decode receipt %d: %v", seq, err)
		}
		receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelope)
		if err != nil {
			r.t.Fatalf("decode receipt %d: %v", seq, err)
		}
		name := fmt.Sprintf("%s %d", receipt.Kind, receipt.ObjectID)
		if receipt.Kind == contracts.GithubStatusKind {
			name = "status " + receipt.Context
		}
		receipts[name] = append(receipts[name], receipt)
	}
	return receipts
}

func (r *outageRig) missedCopies(receipts map[string][]contracts.GitHubCIReceipt, missed []outageObject, applied uint64) []contracts.GitHubCIReceipt {
	r.t.Helper()
	info, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", cievidence.CopiesStream, err)
	}
	epoch := bus.StreamEpoch(info.Created)
	copies := map[string]uint64{}
	for seq := applied + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(cievidence.CopiesStream, seq)
		if err != nil {
			r.t.Fatalf("read copy %d before it expires: %v", seq, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			r.t.Fatalf("decode copy %d: %v", seq, err)
		}
		if held, twice := copies[envelope.SourceEventID]; twice {
			r.t.Fatalf("copies %d and %d both hold delivery %s", held, seq, envelope.SourceEventID)
		}
		copies[envelope.SourceEventID] = seq
	}
	for name, held := range receipts {
		for _, receipt := range held {
			if !slices.Contains(r.deliveries[name], receipt.DeliveryGUID) {
				r.t.Fatalf("%s holds a receipt of %s, delivery %s, that no accepted delivery explains", cievidence.ReceiptsStream, name, receipt.DeliveryGUID)
			}
		}
	}
	var ledger, objects []string
	for _, o := range missed {
		objects = append(objects, o.name())
	}
	var lost []contracts.GitHubCIReceipt
	for name, sent := range r.deliveries {
		held := receipts[name]
		for _, delivery := range sent {
			at := outageLastReceipt(held, delivery)
			if at < 0 {
				r.t.Fatalf("%s holds no receipt of %s's accepted delivery %s", cievidence.ReceiptsStream, name, delivery)
			}
			receipt := held[at]
			if !r.during[delivery] {
				if receipt.RawSequence > applied {
					r.t.Fatalf("the receipt of %s's delivery %s before the outage names copy %d, past the applied copy %d", name, delivery, receipt.RawSequence, applied)
				}
				continue
			}
			seq, stored := copies[delivery]
			if !stored || receipt.RawStream != cievidence.CopiesStream || receipt.RawEpoch != epoch || receipt.RawSequence != seq {
				r.t.Fatalf("the receipt of %s's delivery %s names copy %d of %s epoch %d; the stream holds it at %d (held %t) in epoch %d",
					name, delivery, receipt.RawSequence, receipt.RawStream, receipt.RawEpoch, seq, stored, epoch)
			}
			ledger = append(ledger, delivery)
			lost = append(lost, receipt)
			if !slices.Contains(objects, name) {
				r.t.Fatalf("%s had a delivery during the outage but is not a missed object", name)
			}
		}
	}
	if len(ledger) != len(copies) {
		r.t.Fatalf("the stream holds %d copies past copy %d, want the %d accepted deliveries of the outage", len(copies), applied, len(ledger))
	}
	for _, o := range missed {
		if !slices.ContainsFunc(lost, func(receipt contracts.GitHubCIReceipt) bool {
			return slices.Contains(r.deliveries[o.name()], receipt.DeliveryGUID)
		}) {
			r.t.Fatalf("%s (%s) had no delivery during the outage", o.label, o.name())
		}
	}
	slices.SortFunc(lost, func(a, b contracts.GitHubCIReceipt) int { return cmp.Compare(a.RawSequence, b.RawSequence) })
	return lost
}

func outageLastReceipt(held []contracts.GitHubCIReceipt, delivery string) int {
	for i, receipt := range slices.Backward(held) {
		if receipt.DeliveryGUID == delivery {
			return i
		}
	}
	return -1
}

func (r *outageRig) awaitExpired(last uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("copy %d to pass %s's MaxAge of %s on the stream and on the replica %s reads", last,
		cievidence.CopiesStream, outageCopyAge, bus.DispatchCIDurable), func() (string, bool) {
		info, err := r.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		durable, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("copies %d to %d retained, %d undelivered at %s", info.State.FirstSeq, info.State.LastSeq,
			durable.NumPending, bus.DispatchCIDurable), info.State.FirstSeq > last && durable.NumPending == 0
	})
	r.phase(fmt.Sprintf("the copies to %d left %s unread, and the replica %s reads", last, cievidence.CopiesStream, bus.DispatchCIDurable))
}

func (r *outageRig) awaitGap(process *dispatchProcess, gapFirst, first, last uint64, alert bool) {
	t := r.t
	t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := bus.StreamEpoch(stream.Created)
	gap := testwait.Until(t, fmt.Sprintf("the intake's gap row over copies %d to %d", gapFirst, last), func() (string, bool) {
		var from, to int64
		err := r.database.Pool.QueryRow(testwait.Context(t), `select first_seq, last_seq from ci_event_gaps
			where stream_epoch = $1 and first_seq <= $3 and last_seq >= $2 order by id limit 1`,
			epoch, int64(gapFirst), int64(last)).Scan(&from, &to)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no row yet", false
		}
		exact := err == nil && from == int64(gapFirst) && to == int64(last)
		return fmt.Sprintf("a gap over copies %d to %d of epoch %d, want exactly copies %d to %d (%v)", from, to, epoch, gapFirst, last, err), exact
	})
	line := "the alert is not checked across a kill"
	if alert {
		line = testwait.Until(t, "the intake's ERROR line of the gap", func() (string, bool) {
			lines := process.Output.Lines(`msg="` + cievents.CIIntakeGapAlertMessage + `"`)
			return lines, strings.Contains(lines, "reason=retention_prefix")
		})
	}
	loss := testwait.Until(t, "the intake's loss recovery range", func() (string, bool) {
		var phase, reason string
		err := r.database.Pool.QueryRow(testwait.Context(t), `select phase, coalesce(unknown_reason, '') from ci_loss_recovery
			where stream_epoch = $1 and first_seq = $2 and last_seq = $3`, epoch, int64(first), int64(last)).Scan(&phase, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no range yet", false
		}
		if phase == "unknown" {
			t.Fatalf("the loss recovery of copies %d to %d of epoch %d is unknown: %s", first, last, epoch, reason)
		}
		return fmt.Sprintf("copies %d to %d of epoch %d %s (%v)", first, last, epoch, phase, err), err == nil
	})
	r.phase(fmt.Sprintf("the intake recorded the gap, %s; %s; the loss recovery holds %s", gap, strings.TrimSpace(line), loss))
}

func (r *outageRig) awaitReceiptsAcked() {
	r.t.Helper()
	testwait.Until(r.t, "the receipt intake to acknowledge every receipt before the outage", func() (string, bool) {
		state, err := r.js.StreamInfo(cievidence.ReceiptsStream)
		if err != nil {
			return err.Error(), false
		}
		info, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s to %d, %s acknowledged to %d with %d pending and %d unacknowledged",
				cievidence.ReceiptsStream, state.State.LastSeq, cievidence.ReceiptsDurable, info.AckFloor.Stream, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= state.State.LastSeq
	})
}
