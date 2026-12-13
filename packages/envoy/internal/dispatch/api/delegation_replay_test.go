package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func delegationOrdinarySubjectToken(t *testing.T, rig *delegationAPIRig) (string, *brokerCaller) {
	t.Helper()
	fixture := rig.brokerFixture
	subject := fixture.Subject
	response := ciphertest.TokenForm(t, fixture.Broker.URL, subject.Key,
		ciphertest.PodExchangeForm(fixture.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
	if response.Status != http.StatusOK || response.AccessToken == "" {
		t.Fatalf("subject's ordinary pod token = %d %s; want 200 and access token", response.Status, response.Body)
	}
	return response.AccessToken, delegationCaller(t, subject.Key)
}

func delegationSecondSubject(t *testing.T, rig *delegationAPIRig, session, account string) *delegationAPIRig {
	t.Helper()
	subject := rig.brokerFixture.RegisterSubject(t, session, account)
	response := rig.brokerFixture.Trade(t, subject.Session)
	if response.Status != http.StatusOK || response.AccessToken == "" {
		t.Fatalf("real delegation for second subject %q = %d %s; want access token", subject.Session, response.Status, response.Body)
	}
	copy := *rig
	copy.token, copy.subject, copy.person, copy.service = response.AccessToken, subject.Session, subject.Person, subject.Service
	return &copy
}

func TestDelegationReplayIsolation(t *testing.T) {
	t.Parallel()
	rig := newDelegationAPIRig(t)
	own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegation request key isolation")
	other := delegationSecondSubject(t, rig, "acme-second-subject", ciphertest.DelegationAccount)
	ordinaryToken, ordinaryCaller := delegationOrdinarySubjectToken(t, rig)

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/issues/" + own.issue + "/comments"
			key := "delegation-isolation-" + strings.TrimPrefix(prefix, "/api/")
			body := map[string]any{"body": "The same intent under three distinct credentials: " + prefix}
			operation := delegationOperation{name: "first delegated comment", method: http.MethodPost, path: path, body: body, kind: "comment", event: "comment.created"}
			first := rig.send(t, http.MethodPost, path, body, key)
			firstID := rig.requireRecordedOperation(t, operation, first)
			beforeRetry := delegationEffectSnapshot(t, rig)
			retry := rig.send(t, http.MethodPost, path, body, key)
			requireDelegationStatus(t, "same delegation retry", retry, http.StatusCreated)
			if !replayed(retry) || retry.Body.String() != first.Body.String() {
				t.Fatalf("same-delegation retry = %d %s, replay=%v; want original response", retry.Code, retry.Body.String(), replayed(retry))
			}
			delegationUnchanged(t, rig, beforeRetry, "same-delegation retry")

			second := other.send(t, http.MethodPost, path, body, key)
			secondID := other.requireRecordedOperation(t, operation, second)
			if replayed(second) || secondID == firstID {
				t.Fatalf("second subject replayed the first subject's actor: %d %s", second.Code, second.Body.String())
			}

			ordinaryRequest := ordinaryCaller.presenting(t, http.MethodPost, path, ordinaryToken, body)
			ordinaryRequest.Header.Set(contracts.IdempotencyKeyHeader, key)
			ordinary := rig.serve(ordinaryRequest)
			requireDelegationStatus(t, "ordinary subject under delegated key", ordinary, http.StatusCreated)
			self := decodeBody[model.Comment](t, ordinary)
			if replayed(ordinary) || self.ID == firstID || self.ID == secondID || self.Author.ID != rig.subject ||
				!self.Author.Proven || self.Author.Act == nil || self.Author.Act.Session != rig.subject || !self.Author.Act.SessionProven {
				t.Fatalf("ordinary subject got a delegated actor or replay: %s", ordinary.Body.String())
			}
			var records, events int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select (select count(*) from comments where body = $1),
				       (select count(*) from events where type = 'comment.created' and payload->>'body' = $1)
			`, body["body"]).Scan(&records, &events); err != nil {
				t.Fatal(err)
			}
			if records != 3 || events != 3 || delegationKeyCount(t, rig.database, key) != 3 {
				t.Fatalf("three isolated credentials wrote records=%d events=%d keys=%d; want 3 each", records, events, delegationKeyCount(t, rig.database, key))
			}

			routeKey := "forbidden-route-replay-" + strings.TrimPrefix(prefix, "/api/")
			patchBody := map[string]any{"title": "Ordinary session's allowed issue edit " + prefix}
			seed := ordinaryCaller.presenting(t, http.MethodPatch, prefix+"/issues/"+own.issue, ordinaryToken, patchBody)
			seed.Header.Set(contracts.IdempotencyKeyHeader, routeKey)
			requireDelegationStatus(t, "ordinary route replay seed", rig.serve(seed), http.StatusOK)
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "forbidden route under stored key", rig.send(t, http.MethodPatch, prefix+"/issues/"+own.issue, patchBody, routeKey))
			delegationUnchanged(t, rig, before, "forbidden keyed route")
		})
	}

	t.Run("state before existing response", func(t *testing.T) {
		scene := rig.scene(t, own)
		path, key := "/api/v2/comments/"+scene.comment+"/state", "delegated-state-key"
		resolved := rig.send(t, http.MethodPut, path, map[string]any{"state": "resolved"}, key)
		rig.requireRecordedOperation(t, delegationOperation{name: "resolved state seed", kind: "resolution", event: "comment.resolved"}, resolved)
		for _, state := range []string{"open", "accepted", "rejected"} {
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, state+" with stored resolution response", rig.send(t, http.MethodPut, path, map[string]any{"state": state}, key))
			delegationUnchanged(t, rig, before, "forbidden keyed state")
		}
	})
}
