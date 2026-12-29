//go:build ciclientproof

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const outagePartialMarker = "PARTIAL_BODY_MUST_STAY_PRIVATE"
const outageStatusQuery = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}rateLimit{cost}}`

type outageReply struct {
	httpStatus int
	body       string
	remaining  string
	retryAfter string
	cut        bool
	unfinished bool
	graphql    bool
	publish    bool
	holdScope  string
	logText    string
}

func TestCIReceiptRepairPublishesNormalGitHubAnswer(t *testing.T) {
	driveCIReceiptAnswer(t, outageReply{httpStatus: 200, publish: true})
}

func TestCIReceiptRepairGitHubRefusals(t *testing.T) {
	cases := []struct {
		name string
		outageReply
	}{
		{"whole_403_header", outageReply{httpStatus: 403, body: `{"message":"Forbidden"}`, remaining: "0", holdScope: "installation:101", logText: "rate_limited"}},
		{"whole_403_message", outageReply{httpStatus: 403, body: `{"message":"You have exceeded a secondary rate limit."}`, holdScope: "installation:101", logText: "rate_limited"}},
		{"whole_403_escaped_message", outageReply{httpStatus: 403, body: `{"message":"You have exceeded a secondary rate\u0020limit."}`, holdScope: "installation:101", logText: "rate_limited"}},
		{"whole_429_retry_after", outageReply{httpStatus: 429, body: `{"message":"Try again"}`, retryAfter: "93", holdScope: "installation:101", logText: "rate_limited"}},
		{"whole_429_no_retry_after", outageReply{httpStatus: 429, body: `{"message":"Try again"}`, holdScope: "installation:101", logText: "rate_limited"}},
		{"cut_403", outageReply{httpStatus: 403, body: `{"detail":"` + outagePartialMarker, remaining: "0", cut: true, holdScope: "installation:101", logText: "rate_limited"}},
		{"cut_429", outageReply{httpStatus: 429, body: `{"detail":"` + outagePartialMarker, retryAfter: "93", cut: true, holdScope: "installation:101", logText: "rate_limited"}},
		{"rest_429_json_ends_early", outageReply{httpStatus: 429, body: `{"detail":"` + outagePartialMarker, retryAfter: "93", unfinished: true, holdScope: "installation:101", logText: "rate_limited"}},
		{"graphql_200_whole_error", outageReply{httpStatus: 200, graphql: true, body: `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, holdScope: "graphql:installation:101", logText: "rate_limited"}},
		{"graphql_200_cut_error", outageReply{httpStatus: 200, graphql: true, body: `{"data":null,"errors":[{"type":"OTHER","message":"Earlier error"},{"type":"RATE_LIMITED","detail":"` + outagePartialMarker, cut: true, holdScope: "graphql:installation:101", logText: "rate_limited"}},
		{"graphql_200_cut_data_contains_limit_text", outageReply{httpStatus: 200, graphql: true, body: `{"data":{"name":"RATE_LIMITED","detail":"` + outagePartialMarker, cut: true, logText: "unexpected EOF"}},
		{"graphql_200_escaped_error_type", outageReply{httpStatus: 200, graphql: true, body: `{"data":null,"errors":[{"type":"RATE\u005fLIMITED"}]}`, holdScope: "graphql:installation:101", logText: "rate_limited"}},
		{"graphql_200_cut_remaining_header_only", outageReply{httpStatus: 200, graphql: true, body: `{"data":{"detail":"` + outagePartialMarker, remaining: "0", cut: true, logText: "unexpected EOF"}},
		{"graphql_200_cut_retry_after_header_only", outageReply{httpStatus: 200, graphql: true, body: `{"data":{"detail":"` + outagePartialMarker, retryAfter: "93", cut: true, logText: "unexpected EOF"}},
		{"graphql_403_cut_top_level_message", outageReply{httpStatus: 403, graphql: true, body: `{"message":"You have exceeded a secondary rate limit.","errors":[{"type":"RATE_LIMITED"}],"detail":"` + outagePartialMarker, cut: true, holdScope: "installation:101", logText: "rate_limited"}},
		{"graphql_429_cut_secondary_message", outageReply{httpStatus: 429, graphql: true, body: `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit. ` + outagePartialMarker, retryAfter: "93", cut: true, holdScope: "installation:101", logText: "rate_limited"}},
		{"cut_403_no_limit", outageReply{httpStatus: 403, body: `{"detail":"` + outagePartialMarker, cut: true, logText: "unexpected EOF"}},
		{"graphql_200_last_point", outageReply{httpStatus: 200, graphql: true, remaining: "0", publish: true, holdScope: "graphql:installation:101"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			driveCIReceiptAnswer(t, tc.outageReply)
		})
	}
}

func driveCIReceiptAnswer(t *testing.T, reply outageReply) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s must name the PostgreSQL server for this binary proof", storetest.DatabaseURLEnv)
	}
	r := newOutageRig(t)
	control := outageObject{label: "before-outage", kind: contracts.GithubCheckRun, id: 81001, conclusion: "success"}
	missed := outageObject{label: "expired-copy", kind: contracts.GithubCheckRun, id: 81002, conclusion: "failure"}
	retained := outageObject{label: "after-outage", kind: contracts.GithubCheckRun, id: 81003, conclusion: "success"}
	if reply.graphql {
		missed.kind, missed.id, missed.context = contracts.GithubStatusKind, 85001, "ci/receipt-proof"
	}
	var reads atomic.Int32
	r.env["DISPATCH_GITHUB_API_BASE"] = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		r.serveGitHub(w, req, missed, reply, &reads)
	}})
	awaitListener := r.listen()
	first := r.start("first boot")
	awaitListener()
	r.send(control, true)
	r.awaitCopiesApplied("the pre-outage control")
	r.awaitRow(control, false)
	r.awaitReceiptsAcked()
	applied := r.copyPosition()
	stop(t, first)

	r.down = true
	r.setMaxAge(cievidence.ReceiptsStream, outageReceiptAge)
	r.send(missed, true)
	lost := r.missedCopies(r.receipts(), []outageObject{missed}, applied)
	if len(lost) != 1 || lost[0].RawSequence != applied+1 {
		t.Fatalf("the gap must cover exactly the missed receipt after copy %d, got %v", applied, lost)
	}
	seq := lost[0].RawSequence
	r.setMaxAge(cievidence.CopiesStream, outageCopyAge)
	r.awaitExpired(seq)
	if _, err := r.js.GetMsg(cievidence.CopiesStream, seq); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("expired copy %d still readable or read failed: %v", seq, err)
	}
	if reads.Load() != 0 {
		t.Fatal("GitHub received a repair read before the repair boot")
	}
	r.setMaxAge(cievidence.CopiesStream, outageRetainedAge)
	r.down = false
	r.send(retained, true)

	subject := contracts.GithubCIRepairSubject(outageOwner, outageRepoName)
	lane, err := r.admin.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lane.Unsubscribe() })
	if err := r.admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	second := r.start("repair boot")
	r.awaitGap(second, seq, seq, seq, true)
	r.awaitRow(retained, false)
	if reply.publish {
		r.awaitRow(missed, true)
		msg, err := lane.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the successful repair from %s: %v", subject, err)
		}
		answer := decodeOutageAnswer(t, msg)
		if answer.Kind != missed.kind || answer.Repo != outageRepo || answer.HeadSHA != outageHead ||
			answer.Status != http.StatusOK || answer.Reason != contracts.RepairOverdue || answer.Boundary < seq {
			t.Fatalf("unexpected repair message on %s: %+v", subject, answer)
		}
		if missed.kind == contracts.GithubStatusKind && answer.ObjectName != missed.context ||
			missed.kind != contracts.GithubStatusKind && answer.ObjectID != missed.id {
			t.Fatalf("the repair message names another object: %+v", answer)
		}
		t.Logf("%s published the repair for %s, HTTP %d, copy boundary %d", msg.Subject, missed.name(), answer.Status, answer.Boundary)
	} else {
		line := testwait.Until(t, "the repair to log the failed read of the expired receipt", func() (string, bool) {
			lines := second.Output.Lines(`msg="dispatch ci loss recovery: receipt remains unread"`)
			for _, line := range strings.Split(lines, "\n") {
				if strings.Contains(line, "object_id="+strconv.FormatInt(missed.id, 10)) ||
					reply.graphql && strings.Contains(line, "context="+missed.context) {
					return line, true
				}
			}
			return lines, false
		})
		t.Log(line)
		if !strings.Contains(line, reply.logText) || (reply.holdScope == "" && strings.Contains(line, "rate_limited")) {
			t.Errorf("repair returned %q, want %q", line, reply.logText)
		}
		if (reply.cut || reply.unfinished) && reply.httpStatus != http.StatusOK && reply.holdScope != "" {
			want := fmt.Sprintf("GitHub cut its body off after %d bytes", len(reply.body))
			if !strings.Contains(line, want) {
				t.Errorf("incomplete refusal log %q lacks %q", line, want)
			}
		}
	}
	r.requireClientHold(reply)
	stop(t, second)
	r.requireReceiptCoverage(lost[0], reply.publish)
	if reply.graphql && reply.publish {
		requireOutageStatusPrice(t, second)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("fake GitHub got %d repair reads of %s, want 1", n, missed.name())
	} else {
		t.Logf("fake GitHub got one ci_repair request for %s and sent HTTP %d (cut=%t, unfinished=%t)", missed.name(), reply.httpStatus, reply.cut, reply.unfinished)
	}
	if !reply.publish {
		if row, err := r.row(missed); err != nil || row.found {
			t.Errorf("refused object acquired a CI row: %+v (%v)", row, err)
		}
		msg, err := lane.NextMsg(250 * time.Millisecond)
		if !errors.Is(err, nats.ErrTimeout) {
			t.Errorf("expected no message on %s, got %+v (%v)", subject, msg, err)
		} else {
			t.Logf("%s held no publication for %s", subject, missed.name())
		}
	}
	if reply.cut || reply.unfinished {
		if strings.Contains(second.Output.String(), outagePartialMarker) {
			t.Error("Dispatch logged the incomplete body marker")
		} else {
			t.Log("Dispatch output contained no incomplete body marker")
		}
	}
}

func (r *outageRig) requireReceiptCoverage(receipt contracts.GitHubCIReceipt, published bool) {
	r.t.Helper()
	var answered int64
	var uncovered bool
	err := r.database.Pool.QueryRow(testwait.Context(r.t), `select d.answered_through, exists (
		select 1 from ci_receipt_uncovered u
		where u.delivery_guid = d.delivery_guid and u.raw_stream = d.raw_stream
		and u.stream_epoch = d.stream_epoch and u.raw_seq = d.raw_seq)
		from ci_receipt_debts d where d.delivery_guid = $1 and d.raw_stream = $2
		and d.stream_epoch = $3 and d.raw_seq = $4`,
		receipt.DeliveryGUID, receipt.RawStream, receipt.RawEpoch, int64(receipt.RawSequence)).Scan(&answered, &uncovered)
	if err != nil {
		r.t.Fatalf("read coverage of missed receipt %s: %v", receipt.DeliveryGUID, err)
	}
	covered := answered >= int64(receipt.RawSequence)
	if covered != published || uncovered == published {
		r.t.Errorf("missed receipt %s copy=%d answered_through=%d uncovered=%t, want covered=%t",
			receipt.DeliveryGUID, receipt.RawSequence, answered, uncovered, published)
	}
	r.t.Logf("missed receipt %s copy=%d answered_through=%d uncovered=%t", receipt.DeliveryGUID, receipt.RawSequence, answered, uncovered)
}

func requireOutageStatusPrice(t *testing.T, process *dispatchProcess) {
	t.Helper()
	var attempt uint64
	for line := range strings.Lines(process.Output.Lines(githubrate.ReceiptMsg)) {
		var receipt githubrate.Receipt
		if err := json.Unmarshal([]byte(line), &receipt); err != nil {
			t.Fatalf("decode GitHub receipt %q: %v", line, err)
		}
		if receipt.Kind == "attempt" && receipt.Caller == "ci_repair" && receipt.API == "graphql" {
			attempt = receipt.Attempt
			if receipt.Installation != "101" {
				t.Errorf("GraphQL repair attempt named installation %q, want 101", receipt.Installation)
			}
		}
		if attempt != 0 && receipt.Kind == "price" && receipt.Attempt == attempt {
			if receipt.Outcome != "priced" || receipt.Amount == nil || *receipt.Amount != 7 {
				t.Fatalf("status query's GitHub cost receipt: %s, want 7 points", line)
			}
			t.Log(line)
			return
		}
	}
	t.Fatal("Dispatch logged no cost receipt for the GraphQL repair attempt")
}

func decodeOutageAnswer(t *testing.T, msg *nats.Msg) contracts.CIRepair {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode published envelope: %v", err)
	}
	answer, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil {
		t.Fatalf("decode published repair: %v", err)
	}
	return answer
}

func (r *outageRig) start(label string) *dispatchProcess {
	r.t.Helper()
	process := startDispatchProcessWith(r.t, r.databaseURL, dispatchOptions{NATSURL: r.natsURL, SkipProvision: true, Env: r.env, Binary: r.binary})
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("envoy-dispatch output, %s:\n%s", label, process.Output.String())
		}
	})
	process.waitHealthy(r.t)
	testwait.Until(r.t, "the three CI intake positions", func() (string, bool) {
		var count int
		err := r.database.Pool.QueryRow(testwait.Context(r.t), `select count(*) from ci_event_positions where worker = 0 and durable = any($1)`,
			[]string{"dispatch-ci-copies", cievidence.ReceiptsDurable, cievidence.NotificationsDurable}).Scan(&count)
		return fmt.Sprintf("%d of 3 positions, error %v", count, err), err == nil && count == 3
	})
	r.phase(label + " serves")
	return process
}

func (r *outageRig) requireClientHold(reply outageReply) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	if reply.holdScope == "" {
		var count int
		if err := r.database.Pool.QueryRow(ctx, `select count(*) from github_rate_limits where until > now()`).Scan(&count); err != nil || count != 0 {
			r.t.Errorf("active GitHub client holds = %d (%v), want 0", count, err)
		} else {
			r.t.Log("no GitHub client hold was recorded")
		}
		return
	}
	var cause string
	var seconds float64
	var shared bool
	err := r.database.Pool.QueryRow(ctx, `select cause, extract(epoch from until - started_at), coalesce(shared_until, until) > now()
		from github_rate_limits where scope = $1 and until > now()`, reply.holdScope).Scan(&cause, &seconds, &shared)
	if errors.Is(err, pgx.ErrNoRows) {
		r.t.Errorf("GitHub client recorded no active hold for %s", reply.holdScope)
		return
	}
	if err != nil {
		r.t.Fatalf("read the recorded GitHub client hold: %v", err)
	}
	wantCause := "secondary_limit"
	if reply.remaining == "0" || reply.holdScope == "graphql:installation:101" {
		wantCause = "primary_limit"
	}
	wantShared := reply.graphql || wantCause == "secondary_limit"
	if cause != wantCause || shared != wantShared {
		r.t.Errorf("GitHub hold for %s is %s shared=%t, want %s shared=%t", reply.holdScope, cause, shared, wantCause, wantShared)
	}
	minSeconds, maxSeconds := 60.0, 60.0
	if retry, _ := strconv.Atoi(reply.retryAfter); retry > 0 {
		minSeconds, maxSeconds = float64(retry), float64(retry)
	} else if reply.remaining == "0" {
		minSeconds, maxSeconds = 3590, 3600
	}
	if seconds < minSeconds || seconds > maxSeconds {
		r.t.Errorf("GitHub hold for %s lasts %.1fs, want %.1fs to %.1fs", reply.holdScope, seconds, minSeconds, maxSeconds)
	}
	r.t.Logf("GitHub client recorded hold scope=%s cause=%s duration=%.1fs shared=%t", reply.holdScope, cause, seconds, shared)
	if reply.graphql && wantCause == "secondary_limit" {
		var appHold bool
		err := r.database.Pool.QueryRow(ctx, `select exists(select 1 from github_rate_limits where scope = 'graphql' and until > now())`).Scan(&appHold)
		if err != nil || !appHold {
			r.t.Errorf("secondary GitHub refusal did not hold the App's GraphQL queries: %v", err)
		} else {
			r.t.Log("GitHub also held GraphQL queries across the App")
		}
	}
}

func (r *outageRig) serveGitHub(w http.ResponseWriter, req *http.Request, missed outageObject, reply outageReply, reads *atomic.Int32) {
	header := w.Header()
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Remaining", "4999")
	header.Set("X-RateLimit-Used", "1")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
	if req.UserAgent() == ciRepairUserAgent {
		if reply.graphql && req.Method == http.MethodPost && req.URL.Path == "/graphql" {
			var query struct {
				Query string            `json:"query"`
				Vars  map[string]string `json:"variables"`
			}
			if err := json.NewDecoder(req.Body).Decode(&query); err != nil || query.Query != outageStatusQuery ||
				query.Vars["context"] != missed.context || query.Vars["owner"] != outageOwner || query.Vars["name"] != outageRepoName || query.Vars["oid"] != outageHead {
				r.t.Errorf("repair sent an unexpected status query: %+v (%v)", query, err)
				http.Error(w, "unexpected status query", http.StatusBadRequest)
				return
			}
			header.Set("X-RateLimit-Resource", "graphql")
			r.writeGitHubReply(w, missed, reply, reads)
			return
		}
		if !reply.graphql && req.Method == http.MethodGet && req.URL.Path == outageRepoPath+"/check-runs/"+strconv.FormatInt(missed.id, 10) {
			r.writeGitHubReply(w, missed, reply, reads)
			return
		}
	}
	installation := map[string]any{"id": outageInstallation, "app_id": 4242, "app_slug": "multiprocess", "account": map[string]any{"login": outageOwner},
		"repository_selection": "selected", "permissions": map[string]any{"actions": "read", "checks": "read", "metadata": "read", "statuses": "read"}}
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/app":
		outageWrite(w, http.StatusOK, map[string]any{"id": 4242, "slug": "multiprocess", "name": "Dispatch"})
	case req.Method == http.MethodGet && req.URL.Path == "/app/installations":
		outageWrite(w, http.StatusOK, []any{installation})
	case req.Method == http.MethodGet && (req.URL.Path == "/app/installations/101" || req.URL.Path == outageRepoPath+"/installation"):
		outageWrite(w, http.StatusOK, installation)
	case req.Method == http.MethodPost && req.URL.Path == "/app/installations/101/access_tokens":
		outageWrite(w, http.StatusCreated, map[string]any{"token": "ghs_ci_copy_outage", "expires_at": outageTime(time.Now().Add(time.Hour)),
			"repository_selection": "selected", "repositories": []any{outageRepository()}})
	case req.Method == http.MethodGet && req.URL.Path == "/installation/repositories":
		outageWrite(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{outageRepository()}})
	case req.Method == http.MethodGet && req.URL.Path == outageRepoPath:
		outageWrite(w, http.StatusOK, outageRepository())
	case req.Method == http.MethodGet && req.URL.Path == "/rate_limit":
		bucket := map[string]any{"limit": 5000, "used": 1, "remaining": 4999, "reset": time.Now().Add(time.Hour).Unix()}
		outageWrite(w, http.StatusOK, map[string]any{"resources": map[string]any{"core": bucket, "graphql": bucket}, "rate": bucket})
	case req.Method == http.MethodGet && req.URL.Path == "/app/hook/deliveries":
		outageWrite(w, http.StatusOK, []any{})
	default:
		outageWrite(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func (r *outageRig) writeGitHubReply(w http.ResponseWriter, missed outageObject, reply outageReply, reads *atomic.Int32) {
	reads.Add(1)
	if reply.remaining != "" {
		w.Header().Set("X-RateLimit-Remaining", reply.remaining)
	}
	if reply.retryAfter != "" {
		w.Header().Set("Retry-After", reply.retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	if reply.cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(reply.body)+100))
		w.Header().Set("Connection", "close")
	}
	if reply.body != "" {
		w.WriteHeader(reply.httpStatus)
		if _, err := bytes.NewBufferString(reply.body).WriteTo(w); err != nil {
			r.t.Errorf("write fake GitHub response: %v", err)
		}
		return
	}
	if !reply.graphql {
		outageWrite(w, reply.httpStatus, r.githubObject(missed, true))
		return
	}
	status := map[string]any{"context": missed.context, "state": strings.ToUpper(missed.conclusion), "description": "receipt proof",
		"targetUrl": "https://ci.example/receipt-proof", "createdAt": outageTime(r.base.Add(3 * time.Minute))}
	outageWrite(w, reply.httpStatus, map[string]any{
		"data": map[string]any{
			"rateLimit":  map[string]any{"cost": 7},
			"repository": map[string]any{"object": map[string]any{"status": map[string]any{"context": status}}},
		},
	})
}

func outageWrite(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
