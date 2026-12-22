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
	t       *testing.T
	r       *rig
	role    string
	session string
	active  bool
	control bool
	lost    atomic.Bool
	replay  atomic.Bool
	retried atomic.Bool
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
		if res.Request.Header.Get(lostHeader) == "1" && res.StatusCode == http.StatusOK {
			o.lost.Store(true)
			return errors.New("discard the response to a stored operator notice")
		}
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
			if json.Unmarshal(body, &sent) == nil && sent.Topic == "notifications.role."+o.role &&
				strings.Contains(sent.Message, "workspace-no-reader") {
				switch {
				case o.replay.Load():
					o.retried.Store(true)
				case o.lost.Load():
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				default:
					req.Header.Set(lostHeader, "1")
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

func (o *faultRigOperator) awaitQueue(want int) {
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
	writeFaultRigEvidence(o.t, o.r, fmt.Sprintf("pending-operator-notices-%d", want), state)
}

func (o *faultRigOperator) check(boot func(*overrides), faults map[string]record.ControllerNotice) int {
	o.t.Helper()
	if !o.active && !o.control {
		o.awaitQueue(3)
		testwait.WithinPolling(o.t, 2*time.Minute, time.Second, "an operator notice was retried while unclaimed", func() bool {
			var tried bool
			err := o.r.st.Pool().QueryRow(o.t.Context(), `select exists(select 1 from outbox
				where project = $1 and kind = 'operator_notice' and attempts > 0)`, o.r.cfg.Project).Scan(&tried)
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
		o.awaitQueue(3)
		o.claim()
	}

	if o.active && !o.control {
		o.awaitQueue(1)
		if !o.lost.Load() || len(o.delivered()) != 3 {
			o.t.Fatal("the control did not lose the listener's response after storing all three faults")
		}
		o.r.d.stop()
		o.replay.Store(true)
		o.r.bootWith(boot)
	}
	o.awaitQueue(0)
	if o.active && !o.control && !o.retried.Load() {
		o.t.Fatal("the restarted daemon did not retry the fault with the lost response")
	}
	if !o.control {
		o.r.d.stop()
		o.r.bootWith(boot)
		o.awaitQueue(0)
	}
	got := o.delivered()
	writeFaultRigEvidence(o.t, o.r, "operator-deliveries", got)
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
		if err := json.Unmarshal(notice.Evidence, &evidence); err != nil || !claim.KeyOfProject(o.r.cfg.Project, notice.Issue) ||
			notice.OpenedAt.IsZero() || !reflect.DeepEqual(evidence, faults[kind]) {
			o.t.Fatalf("%s delivered %s with issue %q and evidence %+v; want its own issue or project and %+v (%v)", o.r.cfg.Project, kind, notice.Issue, evidence, faults[kind], err)
		}
	}
	return missing
}
