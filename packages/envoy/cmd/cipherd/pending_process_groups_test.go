//go:build hotreadsprocess

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// These provider stands follow groups_test.go::groupStands' IAM and Directory
// protocols. Unlike its injected TokenSource, the actual child uses normal main,
// OwnGoogleCredential, authorized_user ADC, TLS verification and NewTokenSource.
// The proxy only tunnels the canonical IAM authority to the owned TLS stand.
// No production endpoint/setting, resolver or group membership is injected.
// Group membership and outsider isolation are read through actual /v1/pending pages.
type pendingGroupStand struct {
	env                                       []string
	refresh, iam, directory, connect, refused atomic.Int64
}

func pendingGroups(t *testing.T) *pendingGroupStand {
	t.Helper()
	stand := &pendingGroupStand{}
	private := t.TempDir()
	ownToken, readerToken := "synthetic-pod-access", "synthetic-directory-access"
	// The ADC's client secret and refresh token are random values made for this run alone.
	clientSecret, refreshToken := rand.Text(), rand.Text()
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/token" || r.ParseForm() != nil || r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != refreshToken {
			stand.refused.Add(1)
			http.Error(w, "invalid synthetic refresh", 400)
			return
		}
		stand.refresh.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": ownToken, "token_type": "Bearer", "expires_in": 3600})
	}))
	t.Cleanup(tokens.Close)
	pendingJSON(t, filepath.Join(private, "adc.json"), map[string]string{"type": "authorized_user", "client_id": "synthetic-client", "client_secret": clientSecret, "refresh_token": refreshToken, "token_uri": tokens.URL + "/token"})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pending-process-local-iam"}, DNSNames: []string{"iamcredentials.googleapis.com"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	encoded, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encoded}))
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(private, "iam-ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	emptyCA := filepath.Join(private, "empty-ca-directory")
	if err := os.Mkdir(emptyCA, 0o700); err != nil {
		t.Fatal(err)
	}
	iam := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request secrets.GenerateAccessTokenRequest
		if r.Method != "POST" || r.Host != "iamcredentials.googleapis.com" || r.URL.Path != "/v1/projects/-/serviceAccounts/"+wiredReader+":generateAccessToken" || r.Header.Get("Authorization") != "Bearer "+ownToken || json.NewDecoder(r.Body).Decode(&request) != nil || !slices.Equal(request.Scope, []string{groups.Scope}) {
			stand.refused.Add(1)
			http.Error(w, "invalid synthetic IAM request", 403)
			return
		}
		stand.iam.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": readerToken, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	iam.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	iam.Config.ErrorLog = log.New(io.Discard, "", 0)
	iam.StartTLS()
	t.Cleanup(iam.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "iamcredentials.googleapis.com:443" {
			stand.refused.Add(1)
			http.Error(w, "only the canonical IAM authority is permitted", 403)
			return
		}
		upstream, err := net.Dial("tcp", strings.TrimPrefix(iam.URL, "https://"))
		if err != nil {
			stand.refused.Add(1)
			http.Error(w, "local IAM unavailable", 502)
			return
		}
		downstream, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			stand.refused.Add(1)
			return
		}
		stand.connect.Add(1)
		_, _ = buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		if buffered.Flush() != nil {
			_ = upstream.Close()
			_ = downstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close() }()
		_, _ = io.Copy(downstream, upstream)
		_ = downstream.Close()
	}))
	t.Cleanup(proxy.Close)
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/admin/directory/v1/groups/"+wiredGroup+"/members" || r.Header.Get("Authorization") != "Bearer "+readerToken || r.URL.Query().Get("includeDerivedMembership") != "true" {
			stand.refused.Add(1)
			http.Error(w, "invalid synthetic Directory request", 403)
			return
		}
		stand.directory.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{{"email": wiredMember, "type": "USER", "role": "MEMBER"}}})
	}))
	t.Cleanup(directory.Close)
	stand.env = []string{"DEV_STACK_PENDING_DIRECTORY_URL=" + directory.URL, "DEV_STACK_PENDING_ADC_FILE=" + filepath.Join(private, "adc.json"), "DEV_STACK_PENDING_HTTPS_PROXY=" + proxy.URL, "DEV_STACK_PENDING_CA_FILE=" + caFile, "DEV_STACK_PENDING_CA_DIR=" + emptyCA}
	return stand
}

func (s *pendingGroupStand) facts() map[string]int64 {
	return map[string]int64{"adc_refresh": s.refresh.Load(), "canonical_iam_connect": s.connect.Load(), "iam_mint": s.iam.Load(), "directory_members": s.directory.Load(), "unexpected_provider_requests": s.refused.Load()}
}

func pendingGroupPaging(t *testing.T, stack *pendingStack, pods podclient.Pods, pod podclient.Pod, e *pendingEvidence) {
	t.Helper()
	_ = pendingSignIn(t, stack.exports["DISPATCH_URL"], wiredMember)
	_ = pendingSignIn(t, stack.exports["DISPATCH_URL"], wiredOutsider)
	request := pods.Ask(pod, "TEAM_KEY")
	if request.RecordID == nil || request.State != "pending" {
		t.Fatal("authentic group request did not pend")
	}
	ids := storetest.ClonePendingRecords(t, stack.store, *request.RecordID, 101)
	complete := true
	var answers []map[string]any
	for _, states := range [][]string{nil, {"pending", "expired"}} {
		member, pages, ok := pendingWalk(t, stack, wiredMember, states, "100")
		outsider, outsiderPages, outsiderOK := pendingWalk(t, stack, wiredOutsider, states, "100")
		complete = complete && ok && len(pages) == 2 && pendingSame(member, ids, stack.exports["AGENT_SECRETS_URL"], true) && outsiderOK && len(outsider) == 0
		answers = append(answers, map[string]any{"states": states, "member_pages": pages, "outsider_pages": outsiderPages})
	}
	facts := stack.groups.facts()
	reached := facts["adc_refresh"] > 0 && facts["canonical_iam_connect"] > 0 && facts["iam_mint"] > 0 && facts["directory_members"] > 0 && facts["unexpected_provider_requests"] == 0
	e.row(t, "scope/group", reached && complete,
		map[string]any{"expected_ids": ids, "member": wiredMember, "outsider": wiredOutsider, "answers": answers, "provider_events": facts})
	pods.Cancel(pod, request.RequestID)
}
