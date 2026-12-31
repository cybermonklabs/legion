//go:build testhooks

package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processcontrol"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAProcessAnswersTheAssociatedDataItsProducerUsed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	control := processcontrol.New()
	t.Cleanup(func() { _ = control.Close() })
	const signingKey = "process-control-fixture-signing-key"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SigningKey: signingKey,
		Configure:  control.Configure,
	})
	process.waitHealthy(t)
	if err := control.Ready(testwait.ReadingContext(t)); err != nil {
		t.Fatal(err)
	}
	build, err := control.ReleaseBuild(t.Context())
	if err != nil || build == "" {
		t.Fatalf("the running binary answered the release build %q (%v)", build, err)
	}
	testwait.Until(t, "the running binary's release receipt", func() (string, bool) {
		var held bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from release_pass_receipts where pass = 'version-counts-fill' and build = $1)`, build).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return build, held
	})
	_, first := process.createIssue(t)
	created := process.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"STOP","title":"Another producer request","spec":"after","force":true}`, http.StatusCreated)
	var second struct {
		ID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &second); err != nil || second.ID == "" {
		t.Fatalf("create the second document: %v: %s", err, created)
	}
	block, err := aes.NewCipher(auth.SingleSigningKey(signingKey).Derive(graph.QuestionMapETagKeyInfo)[0])
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	seal := core.QuestionMapETagSeal{Aeads: []cipher.AEAD{aead}}
	var requests sync.WaitGroup
	for _, id := range []string{first, second.ID} {
		requests.Go(func() {
			answer, err := process.trySendWithin(t.Context(), http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+id, "", asUser(dispatchTestLogin))
			if err != nil || answer.status != http.StatusOK {
				t.Errorf("read the question map of %s: %s (%v)", id, answer, err)
				return
			}
			tag := answer.header.Get("ETag")
			aad, err := control.QuestionMapAAD(t.Context(), tag)
			if err != nil || len(aad) == 0 {
				t.Errorf("read the producer context of %s: %v", id, err)
				return
			}
			state, err := seal.OpenOpaque(aad, strings.Trim(tag, `"`))
			if err != nil || state.DocID != id {
				t.Errorf("the producer tag of %s opened as %+v (%v)", id, state, err)
			}
			if _, err := seal.OpenOpaque([]byte("not the producer's associated data"), strings.Trim(tag, `"`)); err == nil {
				t.Errorf("the tag of %s opened without its producer's associated data", id)
			}
			if strings.Contains(process.Output.String(), string(aad)) || strings.Contains(process.Output.String(), tag) {
				t.Error("the control answer reached the product process's output")
			}
		})
	}
	requests.Wait()
	if aad, err := control.QuestionMapAAD(t.Context(), `"qm3.dW5rbm93bg"`); err == nil || aad != nil {
		t.Fatalf("an unknown tag answered %q (%v), want an error alone", aad, err)
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := control.ReleaseBuild(t.Context()); err == nil {
		t.Error("a closed private channel answered a build")
	}
	if err := process.healthy(t); err != nil {
		t.Errorf("closing the private channel ended the product server: %v", err)
	}
}
