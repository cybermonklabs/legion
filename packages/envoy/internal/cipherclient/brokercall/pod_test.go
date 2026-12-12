package brokercall_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
)

func TestAServiceEnrollsItsPodThroughTheSharedClient(t *testing.T) {
	rig := ciphertest.NewRig(t)
	client := cipherclient.NewSessionClient(cipheraddr.New(rig.URL), &http.Client{Timeout: time.Minute})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := rig.MintAccountPodToken(t, ciphertest.DaemonAccount, "shared-client-pod", time.Hour)
	first, expiry, err := client.EnrollPod(t.Context(), key, token, "legion-daemon", nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.EnrollmentID == "" || !expiry.After(time.Now()) {
		t.Fatal("enrollment returned no live lease")
	}
	second, _, err := client.EnrollPod(t.Context(), key, token, "legion-daemon", nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.EnrollmentID != first.EnrollmentID {
		t.Fatal("the same pod and key enrolled twice")
	}
	self, _, err := client.Self(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	if self.EnrollmentID != first.EnrollmentID {
		t.Fatal("the enrollment cannot prove its own identity")
	}
	if _, _, err := client.EnrollPod(t.Context(), key, "not-a-projected-token", "legion-daemon", nil); err == nil {
		t.Fatal("an invalid token enrolled")
	}
}
