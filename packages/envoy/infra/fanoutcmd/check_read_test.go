package fanoutcmd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const (
	standInToken   = "token-of-the-stand-in-credential"
	standInCluster = "/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
	standInOwner   = "/apis/apps/v1/namespaces/example-namespace/deployments/example-owner"
	standInAbsent  = "/apis/apps/v1/namespaces/example-namespace/deployments/envoy-turn-on-check-absent"
	standInTarget  = "example-project/us-central1/example-cluster/example-namespace/example-owner"
	standInLabel   = "example.com/owner-serves"
)

type standIns struct {
	cluster            int
	lacks              string
	deployment         int
	absent             int
	absentBody         []byte
	ownerServes        string
	unlabelled         bool
	labelKey           string
	foreignCA          bool
	redirectPath       string
	redirectStatus     int
	redirectLocation   string
	redirectNoLocation bool
	redirectTruncated  bool
	redirectRecorder   http.Handler
}

type checkReadVector struct {
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout"`
}

func readCaptured(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "captured", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func encodeObject(t *testing.T, object map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func answer(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func googleError(status int) []byte {
	return fmt.Appendf(nil, `{"error":{"code":%d,"message":"the stand-in answers %d","status":"%s"}}`, status, status, strings.ToUpper(strings.ReplaceAll(http.StatusText(status), " ", "_")))
}

func (s standIns) start(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	owner := readCaptured(t, "deployment.json")
	if s.labelKey != "" {
		owner = bytes.ReplaceAll(owner, []byte(standInLabel), []byte(s.labelKey))
		if bytes.Contains(owner, []byte(standInLabel)) || !bytes.Contains(owner, []byte(`"`+s.labelKey+`": "restore-last-intent.lane-reader.owner-lane"`)) {
			t.Fatalf("the served Deployment does not hold the three rules under %s alone", s.labelKey)
		}
	}
	if s.ownerServes != "" || s.unlabelled {
		deployment := decodeObject(t, owner)
		labels := deployment["metadata"].(map[string]any)["labels"].(map[string]any)
		if s.unlabelled {
			delete(labels, standInLabel)
		} else {
			labels[standInLabel] = s.ownerServes
		}
		owner = encodeObject(t, deployment)
	}
	statuses := map[int][]byte{
		http.StatusOK:        owner,
		http.StatusForbidden: readCaptured(t, "deployment-forbidden.json"),
		http.StatusNotFound:  readCaptured(t, "deployment-not-found.json"),
	}
	requests := new(atomic.Int64)
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if s.redirectRecorder != nil && r.URL.Path == "/redirected" {
			s.redirectRecorder.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+standInToken {
			answer(w, http.StatusUnauthorized, []byte(`{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
			return
		}
		if r.URL.Path == s.redirectPath {
			if !s.redirectNoLocation {
				w.Header().Set("Location", s.redirectLocation)
			}
			if s.redirectTruncated {
				w.Header().Set("Content-Length", "100")
				answer(w, s.redirectStatus, []byte("short"))
				return
			}
			answer(w, s.redirectStatus, nil)
			return
		}
		switch r.URL.Path {
		case standInOwner:
			answer(w, s.deployment, statuses[s.deployment])
		case standInAbsent:
			body := statuses[s.absent]
			if s.absentBody != nil {
				body = s.absentBody
			}
			answer(w, s.absent, body)
		default:
			answer(w, http.StatusNotFound, statuses[http.StatusNotFound])
		}
	}))
	t.Cleanup(kube.Close)

	cluster := decodeObject(t, readCaptured(t, "cluster.json"))
	cluster["endpoint"] = kube.Listener.Addr().String()
	if !s.foreignCA {
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw})
		cluster["masterAuth"].(map[string]any)["clusterCaCertificate"] = base64.StdEncoding.EncodeToString(ca)
	}
	switch s.lacks {
	case "endpoint":
		delete(cluster, "endpoint")
	case "ca":
		delete(cluster["masterAuth"].(map[string]any), "clusterCaCertificate")
	}
	clusterBody := encodeObject(t, cluster)
	gke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case r.Method != http.MethodGet || r.URL.Path != standInCluster:
			answer(w, http.StatusNotFound, googleError(http.StatusNotFound))
		case r.Header.Get("Authorization") != "Bearer "+standInToken:
			answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
		case s.cluster != http.StatusOK:
			answer(w, s.cluster, googleError(s.cluster))
		default:
			answer(w, http.StatusOK, clusterBody)
		}
	}))
	t.Cleanup(gke.Close)
	return gke.URL + "/", requests
}

func standInCredential(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: standInToken}), nil
}

type tokenless struct{}

func (tokenless) Token() (*oauth2.Token, error) {
	return nil, errors.New("the stand-in metadata server has no service account for this pod")
}

func checkReadArgs(target string) []string {
	return []string{"--owner-serves-label", standInLabel, target}
}

func runCheckRead(t *testing.T, args []string, apis checkReadAPIs) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := checkRead(t.Context(), args, &stdout, &stderr, apis)
	t.Logf("stderr: %s", stderr.String())
	return code, stdout.String()
}

type printedReport struct {
	Mode   string           `json:"mode"`
	Target string           `json:"target"`
	OK     bool             `json:"ok"`
	Error  *string          `json:"error"`
	Steps  []map[string]any `json:"steps"`
}

func decodeReport(t *testing.T, stdout string) printedReport {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(stdout))
	decoder.DisallowUnknownFields()
	var report printedReport
	if err := decoder.Decode(&report); err != nil {
		t.Fatalf("stdout %q is not one report: %v", stdout, err)
	}
	if decoder.More() {
		t.Fatalf("stdout %q holds more than one JSON value", stdout)
	}
	return report
}

func passedStep(name string, status int) map[string]any {
	step := map[string]any{"name": name, "ok": true}
	if status != 0 {
		step["http_status"] = float64(status)
	}
	return step
}

func skippedStep(name string) map[string]any {
	return map[string]any{"name": name, "ok": false, "skipped": true}
}

func TestTheCheckReadModeExitsByItsSteps(t *testing.T) {
	passing := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden}

	for _, c := range []struct {
		vector       string
		standIns     standIns
		noCredential bool
	}{
		{vector: "all-pass", standIns: passing},
		{vector: "deployment-denied", standIns: standIns{cluster: http.StatusOK, deployment: http.StatusForbidden, absent: http.StatusForbidden}},
		{vector: "cluster-refused", standIns: standIns{cluster: http.StatusForbidden, deployment: http.StatusOK, absent: http.StatusForbidden}},
		{vector: "malformed-target", standIns: passing},
		{vector: "no-credential", standIns: passing, noCredential: true},
	} {
		t.Run(c.vector, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "check-read", c.vector+".json"))
			if err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			var vector checkReadVector
			if err := decoder.Decode(&vector); err != nil {
				t.Fatalf("%s: %v", c.vector, err)
			}
			gke, requests := c.standIns.start(t)
			apis := checkReadAPIs{credential: standInCredential, gkeEndpoint: gke}
			if c.noCredential {
				t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
				apis.credential = applicationDefault
			}
			code, stdout := runCheckRead(t, vector.Args, apis)
			if code != vector.ExitCode || stdout != vector.Stdout {
				t.Errorf("exit %d, stdout %q; want exit %d, stdout %q", code, stdout, vector.ExitCode, vector.Stdout)
			}
			if code == 2 && requests.Load() != 0 {
				t.Errorf("the stand-ins took %d requests before an exit 2, want none", requests.Load())
			}
		})
	}

	t.Run("other_refused fails on a 404", func(t *testing.T) {
		gke, _ := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusNotFound}.start(t)
		code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
		report := decodeReport(t, stdout)
		want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), passedStep("label", 0), {"name": "other_refused", "ok": false, "http_status": float64(404)}}
		if code != 1 || report.OK || !reflect.DeepEqual(report.Steps, want) {
			t.Errorf("exit %d, report %s; want exit 1 with other_refused failed on its 404", code, stdout)
		}
	})

	for _, c := range []struct {
		name string
		body string
	}{
		{"an empty body", ""},
		{"a plain-text body naming the absent Deployment", "deployments.apps \"envoy-turn-on-check-absent\" is forbidden\n"},
		{"a body that is no Status", `{"error":"forbidden"}`},
		{"a Status of another reason", `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"deployments.apps \"envoy-turn-on-check-absent\" is forbidden","reason":"Unauthorized","details":{"name":"envoy-turn-on-check-absent","group":"apps","kind":"deployments"},"code":403}`},
		{"a Forbidden Status naming another Deployment", `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"deployments.apps \"example-owner\" is forbidden","reason":"Forbidden","details":{"name":"example-owner","group":"apps","kind":"deployments"},"code":403}`},
		{"a Forbidden Status whose message names another Deployment", `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"deployments.apps \"example-owner\" is forbidden","reason":"Forbidden","code":403}`},
	} {
		t.Run("other_refused fails on a 403 with "+c.name, func(t *testing.T) {
			gke, _ := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, absentBody: []byte(c.body)}.start(t)
			code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			report := decodeReport(t, stdout)
			want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), passedStep("label", 0), {"name": "other_refused", "ok": false, "http_status": float64(403)}}
			if code != 1 || report.OK || !reflect.DeepEqual(report.Steps, want) {
				t.Errorf("exit %d, report %s; want exit 1 with other_refused failed on its 403", code, stdout)
			}
		})
	}

	t.Run("other_refused passes on a Forbidden Status whose message names the absent Deployment", func(t *testing.T) {
		body := `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"deployments.apps \"envoy-turn-on-check-absent\" is forbidden","reason":"Forbidden","code":403}`
		gke, _ := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, absentBody: []byte(body)}.start(t)
		code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
		report := decodeReport(t, stdout)
		want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), passedStep("label", 0), passedStep("other_refused", 403)}
		if code != 0 || !report.OK || !reflect.DeepEqual(report.Steps, want) {
			t.Errorf("exit %d, report %s; want exit 0", code, stdout)
		}
	})

	t.Run("a transport error on get_cluster", func(t *testing.T) {
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: closed.URL + "/"})
		report := decodeReport(t, stdout)
		if code != 1 || report.OK || report.Error != nil || len(report.Steps) != 4 {
			t.Fatalf("exit %d, report %s; want exit 1 with four steps", code, stdout)
		}
		cluster := report.Steps[0]
		if text, _ := cluster["error"].(string); text == "" {
			t.Errorf("get_cluster %v has no error text", cluster)
		}
		delete(cluster, "error")
		want := []map[string]any{{"name": "get_cluster", "ok": false}, skippedStep("get_deployment"), skippedStep("label"), skippedStep("other_refused")}
		if !reflect.DeepEqual(report.Steps, want) {
			t.Errorf("steps %v, want %v beside get_cluster's error", report.Steps, want)
		}
	})

	for _, lacks := range []string{"endpoint", "ca"} {
		t.Run("a cluster answer with no "+lacks, func(t *testing.T) {
			gke, requests := standIns{cluster: http.StatusOK, lacks: lacks, deployment: http.StatusOK, absent: http.StatusForbidden}.start(t)
			code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			report := decodeReport(t, stdout)
			want := []map[string]any{{"name": "get_cluster", "ok": false, "http_status": float64(200)}, skippedStep("get_deployment"), skippedStep("label"), skippedStep("other_refused")}
			if code != 1 || report.OK || !reflect.DeepEqual(report.Steps, want) {
				t.Errorf("exit %d, report %s; want exit 1 with get_cluster failed on its 200", code, stdout)
			}
			if requests.Load() != 1 {
				t.Errorf("the stand-ins took %d requests, want get_cluster's alone", requests.Load())
			}
		})
	}

	t.Run("a Kubernetes endpoint whose certificate the cluster's CA did not sign", func(t *testing.T) {
		gke, requests := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, foreignCA: true}.start(t)
		code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
		report := decodeReport(t, stdout)
		if code != 1 || report.OK || report.Error != nil || len(report.Steps) != 4 {
			t.Fatalf("exit %d, report %s; want exit 1 with four steps", code, stdout)
		}
		for _, i := range []int{1, 3} {
			if text, _ := report.Steps[i]["error"].(string); text == "" {
				t.Errorf("%v has no error text", report.Steps[i])
			}
			delete(report.Steps[i], "error")
		}
		want := []map[string]any{passedStep("get_cluster", 200), {"name": "get_deployment", "ok": false}, skippedStep("label"), {"name": "other_refused", "ok": false}}
		if !reflect.DeepEqual(report.Steps, want) {
			t.Errorf("steps %v, want %v beside the two errors", report.Steps, want)
		}
		if requests.Load() != 1 {
			t.Errorf("the stand-ins took %d requests, want get_cluster's alone", requests.Load())
		}
	})

	for _, c := range []struct {
		name  string
		owner standIns
	}{
		{"an owner whose label names two of the three rules", standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, ownerServes: "restore-last-intent.lane-reader"}},
		{"an owner without the label", standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, unlabelled: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			gke, _ := c.owner.start(t)
			code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			report := decodeReport(t, stdout)
			want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), {"name": "label", "ok": false}, passedStep("other_refused", 403)}
			if code != 1 || report.OK || !reflect.DeepEqual(report.Steps, want) {
				t.Errorf("exit %d, report %s; want exit 1 with label failed", code, stdout)
			}
		})
	}

	t.Run("an owner holding the three rules under the key passed, example.org/owner-serves", func(t *testing.T) {
		gke, _ := standIns{cluster: http.StatusOK, deployment: http.StatusOK, absent: http.StatusForbidden, labelKey: "example.org/owner-serves"}.start(t)
		code, stdout := runCheckRead(t, []string{"--owner-serves-label", "example.org/owner-serves", standInTarget}, checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
		report := decodeReport(t, stdout)
		want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), passedStep("label", 0), passedStep("other_refused", 403)}
		if code != 0 || !report.OK || !reflect.DeepEqual(report.Steps, want) {
			t.Errorf("exit %d, report %s; want exit 0 with every step passed", code, stdout)
		}
	})

	for _, key := range []string{"example.com/other-owner-serves", strings.Repeat("k", 63), strings.Repeat("a", 253) + "/" + strings.Repeat("k", 63)} {
		t.Run(fmt.Sprintf("an owner holding the three rules under another key than the one passed, %.40q", key), func(t *testing.T) {
			gke, _ := passing.start(t)
			code, stdout := runCheckRead(t, []string{"--owner-serves-label", key, standInTarget}, checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			report := decodeReport(t, stdout)
			want := []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), {"name": "label", "ok": false}, passedStep("other_refused", 403)}
			if code != 1 || report.OK || !reflect.DeepEqual(report.Steps, want) {
				t.Errorf("exit %d, report %s; want exit 1 with label failed", code, stdout)
			}
		})
	}

	for _, c := range []struct {
		name string
		args []string
	}{
		{"no --owner-serves-label", []string{standInTarget}},
		{"--owner-serves-label with no value", []string{"--owner-serves-label"}},
		{"an empty key", []string{"--owner-serves-label", "", standInTarget}},
		{"a key with an empty prefix", []string{"--owner-serves-label", "/owner-serves", standInTarget}},
		{"a key with an empty name", []string{"--owner-serves-label", "example.com/", standInTarget}},
		{"a key with an upper-case prefix", []string{"--owner-serves-label", "Example.com/owner-serves", standInTarget}},
		{"a key with two slashes", []string{"--owner-serves-label", "example.com/owner/serves", standInTarget}},
		{"a key whose name starts with a dash", []string{"--owner-serves-label", "example.com/-owner-serves", standInTarget}},
		{"a key whose name holds 64 characters", []string{"--owner-serves-label", "example.com/" + strings.Repeat("k", 64), standInTarget}},
		{"a key whose prefix holds 254 characters", []string{"--owner-serves-label", strings.Repeat("a", 254) + "/owner-serves", standInTarget}},
		{"no target", []string{"--owner-serves-label", standInLabel}},
		{"two targets", append(checkReadArgs(standInTarget), standInTarget)},
		{"the target before the flag", []string{standInTarget, "--owner-serves-label", standInLabel}},
	} {
		t.Run("a usage error: "+c.name, func(t *testing.T) {
			gke, requests := passing.start(t)
			var stdout, stderr bytes.Buffer
			code := checkRead(t.Context(), c.args, &stdout, &stderr, checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: envoy-infra fanout marks check-read --owner-serves-label <key> ") {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, nothing on stdout and the usage on stderr", code, stdout.String(), stderr.String())
			}
			if requests.Load() != 0 {
				t.Errorf("the stand-ins took %d requests, want none", requests.Load())
			}
		})
	}

	for _, target := range []string{"example-project//example-cluster/example-namespace/example-owner", standInTarget + "/extra", ""} {
		t.Run(fmt.Sprintf("the malformed target %q", target), func(t *testing.T) {
			gke, requests := passing.start(t)
			code, stdout := runCheckRead(t, checkReadArgs(target), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
			report := decodeReport(t, stdout)
			if code != 2 || report.OK || report.Target != target || report.Error == nil || *report.Error != "malformed_target" || report.Steps == nil || len(report.Steps) != 0 {
				t.Errorf("exit %d, report %s; want exit 2 with malformed_target and no steps", code, stdout)
			}
			if requests.Load() != 0 {
				t.Errorf("the stand-ins took %d requests, want none", requests.Load())
			}
		})
	}

	t.Run("a credential that gives no access token", func(t *testing.T) {
		gke, requests := passing.start(t)
		credential := func(context.Context) (oauth2.TokenSource, error) { return tokenless{}, nil }
		code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: credential, gkeEndpoint: gke})
		report := decodeReport(t, stdout)
		if code != 2 || report.OK || report.Error == nil || *report.Error != "no_credential" || report.Steps == nil || len(report.Steps) != 0 {
			t.Errorf("exit %d, report %s; want exit 2 with no_credential and no steps", code, stdout)
		}
		if requests.Load() != 0 {
			t.Errorf("the stand-ins took %d requests, want none", requests.Load())
		}
	})
}

func foreignTLSRecorder(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func TestCheckReadRefusesKubernetesRedirects(t *testing.T) {
	t.Parallel()
	forbidden := readCaptured(t, "deployment-forbidden.json")
	owner := readCaptured(t, "deployment.json")
	for _, response := range []struct {
		name      string
		status    int
		truncated bool
	}{
		{name: "301", status: 301},
		{name: "302", status: 302},
		{name: "303", status: 303},
		{name: "307", status: 307},
		{name: "308", status: 308},
		{name: "302_truncated_body", status: 302, truncated: true},
	} {
		status := response.status
		t.Run(response.name, func(t *testing.T) {
			for _, step := range []struct {
				name string
				path string
				want []map[string]any
			}{
				{
					name: "get_deployment",
					path: standInOwner,
					want: []map[string]any{passedStep("get_cluster", 200), {"name": "get_deployment", "ok": false, "http_status": float64(status)}, skippedStep("label"), passedStep("other_refused", 403)},
				},
				{
					name: "other_refused",
					path: standInAbsent,
					want: []map[string]any{passedStep("get_cluster", 200), passedStep("get_deployment", 200), passedStep("label", 0), {"name": "other_refused", "ok": false, "http_status": float64(status)}},
				},
			} {
				t.Run(step.name, func(t *testing.T) {
					destinations := []string{"http", "foreign-tls", "relative"}
					if response.name == "302" {
						destinations = append(destinations, "malformed-location", "missing-location", "empty-location")
					}
					for _, destination := range destinations {
						t.Run(destination, func(t *testing.T) {
							var destinationRequests, tokenEgress atomic.Int64
							recorder := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								destinationRequests.Add(1)
								if r.Header.Get("Authorization") != "" {
									tokenEgress.Add(1)
								}
								if step.name == "get_deployment" {
									answer(w, http.StatusOK, owner)
									return
								}
								answer(w, http.StatusForbidden, forbidden)
							})
							location := "/redirected"
							switch destination {
							case "http":
								server := httptest.NewServer(recorder)
								t.Cleanup(server.Close)
								location = server.URL + location
							case "foreign-tls":
								server := foreignTLSRecorder(t, recorder)
								location = server.URL + location
							case "malformed-location":
								location = "/bad%zz"
							case "missing-location", "empty-location":
								location = ""
							}
							gke, requests := standIns{
								cluster:            http.StatusOK,
								deployment:         http.StatusOK,
								absent:             http.StatusForbidden,
								redirectPath:       step.path,
								redirectStatus:     status,
								redirectLocation:   location,
								redirectNoLocation: destination == "missing-location",
								redirectTruncated:  response.truncated,
								redirectRecorder:   recorder,
							}.start(t)
							code, stdout := runCheckRead(t, checkReadArgs(standInTarget), checkReadAPIs{credential: standInCredential, gkeEndpoint: gke})
							report := decodeReport(t, stdout)
							if code != 1 || report.OK || report.Mode != "check-read" || report.Target != standInTarget || report.Error != nil || !reflect.DeepEqual(report.Steps, step.want) {
								t.Errorf("exit %d, report %s; want exit 1 with steps %v", code, stdout, step.want)
							}
							if got := destinationRequests.Load(); got != 0 {
								t.Errorf("the redirect destination received %d requests, want none", got)
							}
							if got := tokenEgress.Load(); got != 0 {
								t.Errorf("the redirect destination received %d Authorization headers, want no token egress", got)
							}
							if got := requests.Load(); got != 3 {
								t.Errorf("the stand-ins took %d requests, want only get_cluster and both Kubernetes GETs", got)
							}
						})
					}
				})
			}
		})
	}
}

func TestKubernetesReadCancellationStopsBodyRead(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()
	ca := x509.NewCertPool()
	ca.AddCert(server.Certificate())
	tokens, err := standInCredential(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	api := newKubeAPI(server.Listener.Addr().String(), ca, tokens)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := api.getDeployment(ctx, "example-namespace", "example-owner")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the Kubernetes request did not reach the server")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled body read returned %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Kubernetes body read did not stop after cancellation")
	}
}
