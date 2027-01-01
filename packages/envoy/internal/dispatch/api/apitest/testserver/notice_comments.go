//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type NoticeReceiverRig struct {
	t *testing.T
	*BrokerTokenRig
	Caller *BrokerCaller
	Issue  string
}

func NewNoticeReceiverRig(t *testing.T) *NoticeReceiverRig {
	t.Helper()
	rig := NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true})
	caller := NewBrokerCaller(t)
	rig.Broker.Says("notice-daemon", LiveDaemonTokenOf(caller.Jkt, "TEST"))
	withoutStatus := LiveDaemonTokenOf(caller.Jkt, "TEST")
	withoutStatus.Scope = ""
	rig.Broker.Says("notice-daemon-no-status", withoutStatus)
	ordinary := apitest.LiveNamedToken(caller.Jkt)
	ordinary.Projects = []string{"TEST"}
	rig.Broker.Says("notice-session", ordinary)
	rig.Broker.Says("notice-other-daemon", LiveDaemonTokenOf(caller.Jkt, "OTHER"))
	misnamed := LiveDaemonTokenOf(caller.Jkt, "OTHER")
	misnamed.Projects = []string{"TEST"}
	rig.Broker.Says("notice-misnamed-daemon", misnamed)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Notice receiver", "the source")
	return &NoticeReceiverRig{t: t, BrokerTokenRig: rig, Caller: caller, Issue: issue.Key}
}

func (rig *NoticeReceiverRig) Input(body string) map[string]any {
	return map[string]any{"body": body, "actor": model.Actor{Kind: "session", ID: "legion-daemon:TEST"}}
}

func (rig *NoticeReceiverRig) Send(token, key string, input any) *httptest.ResponseRecorder {
	rig.t.Helper()
	request := rig.Caller.Presenting(rig.t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/notice-comments", token, input)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return rig.Serve(request)
}

func (rig *NoticeReceiverRig) Raw(key string, data []byte) *http.Request {
	rig.t.Helper()
	request := rig.Caller.Presenting(rig.t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/notice-comments", "notice-daemon", nil)
	request.Body = io.NopCloser(bytes.NewReader(data))
	request.ContentLength = int64(len(data))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return request
}

func (rig *NoticeReceiverRig) Fingerprint() string {
	rig.t.Helper()
	var fingerprint string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select concat(
		(select count(*) from comments), ':', (select count(*) from events), ':',
		(select count(*) from comment_mentions), ':', (select count(*) from comment_deliveries), ':',
		(select count(*) from item_person_mentions), ':', (select count(*) from user_threads))`).Scan(&fingerprint); err != nil {
		rig.t.Fatal(err)
	}
	return fingerprint
}
