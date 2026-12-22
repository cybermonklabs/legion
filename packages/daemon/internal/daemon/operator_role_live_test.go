//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type faultRigOperator struct {
	t        *testing.T
	r        *rig
	role     string
	session  string
	active   bool
	control  bool
	lost     atomic.Pointer[listenerwire.PublishResponse]
	replay   atomic.Bool
	retried  atomic.Pointer[listenerwire.PublishResponse]
	attempts atomic.Int64
}

func newFaultRigOperator(t *testing.T, r *rig, active, control bool) *faultRigOperator {
	t.Helper()
	project := strings.ToLower(r.cfg.Project)
	o := &faultRigOperator{t: t, r: r, role: "legion-" + project + "-operator", session: "ses_" + project + "_operator", active: active, control: control}
	subscribe := map[string]any{
		"session_id": o.session, "dir": "/operator", "topics": []string{}, "host": "127.0.0.1",
		"title": "Operator proof", "self_subscribed": true, "capabilities": []string{"prompt_async"},
		"plugin": "operator-proof", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": o.session + "-epoch"},
	}
	o.request("/v1/interests/subscribe", subscribe)
	reader := rigDispatch{base: r.listenerURL, token: r.listenerToken}
	end, ended := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end); <-ended })
	go func() {
		defer close(ended)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-end:
				return
			case <-ticker.C:
				if err := reader.call(http.MethodPost, "/v1/interests/subscribe", subscribe, nil, http.StatusOK); err != nil {
					t.Errorf("renew %s's session: %v", o.session, err)
					return
				}
			}
		}
	}()
	if active || control {
		o.claim()
	}
	if active && !control {
		o.loseResponse()
	}
	return o
}

func (o *faultRigOperator) request(path string, body map[string]any) {
	o.t.Helper()
	reader := controllerInboundClient{rigDispatch{base: o.r.listenerURL, token: o.r.listenerToken}}
	reader.request(o.t, http.MethodPost, path, body, http.StatusOK, nil)
}

func (o *faultRigOperator) claim() {
	o.t.Helper()
	o.request("/v1/roles/set", map[string]any{"session_id": o.session, "role": o.role})
	holder, state, err := o.r.roleHolder(claim.Token(o.role))
	if err != nil || holder != o.session || state != notify.StateLive {
		o.t.Fatalf("%s holds %q in state %q (%v), want live %s", o.role, holder, state, err, o.session)
	}
}

func (o *faultRigOperator) loseResponse() {
	o.t.Helper()
	target, err := url.Parse(o.r.cfg.EnvoyURL)
	if err != nil {
		o.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	const lostHeader = "X-Operator-Proof-Lose-Response"
	proxy.ModifyResponse = func(res *http.Response) error {
		phase := res.Request.Header.Get(lostHeader)
		if phase == "" || res.StatusCode != http.StatusOK {
			return nil
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		var receipt listenerwire.PublishResponse
		if err := json.Unmarshal(body, &receipt); err != nil {
			return err
		}
		if phase == "first" {
			o.lost.Store(&receipt)
			return errors.New("discard the response to a stored operator notice")
		}
		o.retried.Store(&receipt)
		res.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/messages/publish" {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
			var sent listenerwire.PublishRequest
			if json.Unmarshal(body, &sent) == nil && sent.Topic == "notifications.role."+o.role {
				o.attempts.Add(1)
			}
			if sent.Topic == "notifications.role."+o.role && strings.Contains(sent.Message, "workspace-no-reader") {
				switch {
				case o.replay.Load():
					req.Header.Set(lostHeader, "retry")
					req.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
				case o.lost.Load() != nil:
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				default:
					req.Header.Set(lostHeader, "first")
				}
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	o.t.Cleanup(server.Close)
	o.r.cfg.EnvoyURL = server.URL
}

func (o *faultRigOperator) delivered() []record.OperatorNoticeEvidence {
	o.t.Helper()
	var out []record.OperatorNoticeEvidence
	for _, frame := range o.r.storedFor(o.session) {
		var envelope listenerwire.Envelope
		var notice record.OperatorNoticeEvidence
		if json.Unmarshal(frame.data, &envelope) == nil && strings.HasPrefix(envelope.PayloadSummary, "Operator fault on ") &&
			json.Unmarshal([]byte(envelope.Payload), &notice) == nil && notice.Evidence != nil {
			out = append(out, notice)
		}
	}
	return out
}

func (o *faultRigOperator) awaitQueue(stage string, want int) {
	o.t.Helper()
	testwait.WithinPolling(o.t, 2*time.Minute, time.Second, fmt.Sprintf("%s pending operator notices = %d", o.r.cfg.Project, want), func() bool {
		var got int
		err := o.r.st.Pool().QueryRow(o.t.Context(), `select count(*) from outbox where project = $1 and kind = 'operator_notice'`, o.r.cfg.Project).Scan(&got)
		if err != nil {
			o.t.Fatal(err)
		}
		return got == want
	})
	state := readFaultRigState(o.t, o.r)
	if state.OperatorNoticesPending == nil || *state.OperatorNoticesPending != want {
		o.t.Fatalf("%s: CLI pending count %v, want %d", o.r.cfg.Project, state.OperatorNoticesPending, want)
	}
	writeFaultRigEvidence(o.t, o.r, o.r.cfg.Project+"-operator-"+stage+".json", state)
}

func (o *faultRigOperator) check(boot func(*overrides), state faultRigState, issue string, faults map[string]record.ControllerNotice) int {
	o.t.Helper()
	if !o.active && !o.control {
		o.awaitQueue("before-pending-restart", 3)
		testwait.WithinPolling(o.t, 2*time.Minute, time.Second, "an operator notice was retried while unclaimed", func() bool {
			var tried bool
			err := o.r.st.Pool().QueryRow(o.t.Context(), `select exists(select 1 from outbox
				where project = $1 and kind = 'operator_notice' and attempts > 1)`, o.r.cfg.Project).Scan(&tried)
			if err != nil {
				o.t.Fatal(err)
			}
			return tried
		})
		if got := o.delivered(); len(got) != 0 {
			o.t.Fatalf("unclaimed operator session received %+v", got)
		}
		o.r.d.stop()
		o.r.bootWith(boot)
		o.awaitQueue("after-pending-restart", 3)
		o.claim()
	}

	if o.active && !o.control {
		testwait.WithinPolling(o.t, 2*time.Minute, time.Second, "the response to the stored workspace fault was lost", func() bool {
			return o.lost.Load() != nil
		})
		o.awaitQueue("lost-response", 1)
		if len(o.delivered()) != 3 {
			o.t.Fatal("Envoy did not store all three fault messages before the retry")
		}
		o.r.d.stop()
		o.replay.Store(true)
		o.r.bootWith(boot)
	}
	o.awaitQueue("delivered", 0)
	if o.active && !o.control {
		first, retry := o.lost.Load(), o.retried.Load()
		if retry == nil || !retry.Duplicate || first.Holder != o.session || retry.Holder != o.session ||
			first.EventID == "" || first.EventID != retry.EventID || first.DedupeKey == "" || first.DedupeKey != retry.DedupeKey {
			o.t.Fatalf("listener did not confirm the same stored frame on retry: first=%+v retry=%+v", first, retry)
		}
		writeFaultRigEvidence(o.t, o.r, o.r.cfg.Project+"-operator-replayed-receipt.json", retry)
	}
	attempts := o.attempts.Load()
	if !o.control {
		o.r.d.stop()
		o.r.bootWith(boot)
		o.awaitQueue("after-settled-restart", 0)
		if o.active {
			o.probeSettledRestart(issue, attempts)
		}
	}
	got := o.delivered()
	writeFaultRigEvidence(o.t, o.r, o.r.cfg.Project+"-operator-deliveries.json", got)
	missing := 0
	for _, kind := range []string{faultRigGiveUp, faultRigWorkflow, faultRigPod} {
		var matching []record.OperatorNoticeEvidence
		for _, notice := range got {
			if notice.Kind == kind {
				matching = append(matching, notice)
			}
		}
		if len(matching) == 0 {
			o.t.Errorf("missing operator role delivery: %s %s", o.r.cfg.Project, kind)
			missing++
			continue
		}
		if len(matching) != 1 {
			o.t.Fatalf("%s delivered %d copies of %s; want one", o.r.cfg.Project, len(matching), kind)
		}
		var evidence record.ControllerNotice
		notice := matching[0]
		wantIssue := o.r.cfg.Project
		if kind == faultRigPod {
			wantIssue = issue
		}
		var opened time.Time
		for _, fault := range state.OperatorFaults {
			if fault.Kind == kind && fault.Issue == wantIssue {
				opened = fault.OpenedAt
				break
			}
		}
		if err := json.Unmarshal(notice.Evidence, &evidence); err != nil || notice.Issue != wantIssue ||
			opened.IsZero() || !notice.OpenedAt.Equal(opened) || !reflect.DeepEqual(evidence, faults[kind]) {
			o.t.Fatalf("%s delivered %s with issue %q opened %v and evidence %+v; want %s opened %v and %+v (%v)", o.r.cfg.Project, kind, notice.Issue, notice.OpenedAt, evidence, wantIssue, opened, faults[kind], err)
		}
	}
	return missing
}

func (o *faultRigOperator) probeSettledRestart(issue string, attempts int64) {
	o.t.Helper()
	const kind, reason = "operator-proof-restart", "An older fault can carry only its reason."
	if _, err := o.r.st.Pool().Exec(o.t.Context(), `insert into operator_faults (project, issue, kind, dedupe, evidence, opened_at)
		values ($1, $2, $3, $3 || ':' || $2, jsonb_build_object('reason', $4::text), now())`, o.r.cfg.Project, issue, kind, reason); err != nil {
		o.t.Fatal(err)
	}
	testwait.WithinPolling(o.t, 2*time.Minute, time.Second, "a new fault crosses the restarted operator lane", func() bool {
		for _, notice := range o.delivered() {
			if notice.Kind == kind && notice.Issue == issue {
				var got map[string]string
				if err := json.Unmarshal(notice.Evidence, &got); err != nil || len(got) != 1 || got["reason"] != reason {
					o.t.Fatalf("the old fault's evidence changed in delivery: %s (%v)", notice.Evidence, err)
				}
				return true
			}
		}
		return false
	})
	o.awaitQueue("after-restart-probe", 0)
	if got := o.attempts.Load(); got != attempts+1 {
		o.t.Fatalf("the restarted outbox made %d operator publishes, want only the new fault", got-attempts)
	}
}
