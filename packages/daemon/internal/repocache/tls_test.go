package repocache

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/repocache/objectsv1"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The cache serves every route over TLS alone: a plain HTTP request for /tar, with the cache's
// token, gets no tar, and a gRPC call without TLS gets no answer. Control: the same /tar and the
// same call over TLS with the cache's CA are answered.
func TestCacheRefusesPlaintext(t *testing.T) {
	remote := newRemote(t)
	head := git(t, remote, "rev-parse", "main")
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	address := strings.TrimPrefix(c.url, "https://")

	request, err := http.NewRequest(http.MethodGet, "http://"+address+"/tar", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+c.bearer(t))
	plain := &http.Client{Transport: &http.Transport{}}
	if response, err := plain.Do(request); err == nil {
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK || strings.Contains(string(body), "packed-refs") {
			t.Errorf("a plain HTTP /tar answered %d with %d bytes, want no tar", response.StatusCode, len(body))
		}
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	if answer, err := objectsv1.NewObjectsClient(conn).Has(ctx, &objectsv1.HasRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, head)}}); err == nil {
		t.Errorf("a gRPC call without TLS answered %v, want no answer", answer)
	}

	if status, tar := c.getTar(t); status != http.StatusOK || len(tar) == 0 {
		t.Errorf("control: /tar over TLS answered %d with %d bytes, want the tar", status, len(tar))
	}
	answer, err := c.objects(t, c.bearer(t)).Has(testwait.Context(t), &objectsv1.HasRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, head)}})
	if err != nil || len(answer.Present) != 1 || !answer.Present[0] {
		t.Errorf("control: the gRPC call over TLS answered %v (%v), want the commit present", answer, err)
	}
}

// An issue pod's fill, today's checkout path, streams its clone from the cache over TLS, trusting
// the CA its provisioning Secret holds. A CA the cache's certificate does not chain to, and an
// address that is not https://, fail the fill. Control: the first stream succeeds, so a failure is
// the CA's or the scheme's.
func TestTarFetchOverTLS(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	c := start(t, testOptions(t, run))
	c.ready(t)
	stream := func(url string, ca []byte) (workspace.StreamReport, string, error) {
		pool, err := CAPool(ca)
		if err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(t.TempDir(), "widgets.git")
		report, err := workspace.StreamCache(context.Background(), run, workspace.CacheStream{
			Repo: ghrepo.MustParse("acme/widgets"), URL: url, Token: c.bearer(t), CA: pool,
			Log: func(string) {}, Clock: clock.Real(), Bound: workspace.FetchTimeout,
		}, gitDir)
		return report, gitDir, err
	}

	report, gitDir, err := stream(c.url, c.caPEM)
	if err != nil || report.Bytes <= 0 {
		t.Fatalf("StreamCache over TLS with the cache's CA = %+v, %v; want the clone's bytes", report, err)
	}
	if got, want := git(t, gitDir, "--git-dir="+gitDir, "rev-parse", "refs/heads/main"), git(t, remote, "rev-parse", "main"); got != want {
		t.Errorf("the streamed clone's main is %s, want the remote's %s", got, want)
	}
	other, err := NewTLS(time.Now(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := stream(c.url, other.CA); err == nil || !strings.Contains(err.Error(), "certificate signed by unknown authority") {
		t.Errorf("StreamCache trusting another CA = %v, want the certificate refused", err)
	}
	if _, _, err := stream("http://"+strings.TrimPrefix(c.url, "https://"), c.caPEM); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("StreamCache of an http:// address = %v, want a refusal naming https://", err)
	}
}

// Check takes material that serves its name for the renewal window and refuses each way it could
// not: another name, a certificate the CA did not sign, a key of another pair, and a certificate
// that ends within the window.
func TestCheckRefusesMaterialThatCannotServe(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m, err := NewTLS(now, "legion-acme-widgets.legion.svc")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewTLS(now, "legion-acme-widgets.legion.svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Check(now, "legion-acme-widgets.legion.svc"); err != nil {
		t.Fatalf("control: Check of new material = %v, want nil", err)
	}
	for _, tc := range []struct {
		name string
		m    TLS
		at   time.Time
		host string
	}{
		{"another name", m, now, "legion-acme-gadgets.legion.svc"},
		{"another CA", TLS{CA: other.CA, Cert: m.Cert, Key: m.Key}, now, "legion-acme-widgets.legion.svc"},
		{"another key", TLS{CA: m.CA, Cert: m.Cert, Key: other.Key}, now, "legion-acme-widgets.legion.svc"},
		{"no CA", TLS{Cert: m.Cert, Key: m.Key}, now, "legion-acme-widgets.legion.svc"},
		{"within the renewal window", m, now.Add(leafLife - leafRenewal + time.Hour), "legion-acme-widgets.legion.svc"},
	} {
		if err := tc.m.Check(tc.at, tc.host); err == nil {
			t.Errorf("Check of %s = nil, want a refusal", tc.name)
		}
	}
}

// A serving certificate signed again near its end keeps the CA's bytes, so the CA file a running
// issue pod holds still verifies the new certificate. Control: a CA made again has other bytes,
// and the old CA does not verify a certificate the new one signs.
func TestIssueLeafKeepsTheCA(t *testing.T) {
	const host = "legion-acme-widgets.legion.svc"
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m, err := NewTLS(now, host)
	if err != nil {
		t.Fatal(err)
	}
	renewal := now.Add(leafLife - leafRenewal + time.Hour)
	if err := m.Check(renewal, host); err == nil {
		t.Fatalf("the first certificate still serves at %s, past its renewal; the test would renew nothing", renewal)
	}
	renewed, err := m.IssueLeaf(renewal, host)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(renewed.CA, m.CA) || !bytes.Equal(renewed.CAKey, m.CAKey) || bytes.Equal(renewed.Cert, m.Cert) || bytes.Equal(renewed.Key, m.Key) {
		t.Fatal("the renewal changed the CA or kept the old certificate, want the CA's bytes kept and a new certificate and key")
	}
	if err := (TLS{CA: m.CA, Cert: renewed.Cert, Key: renewed.Key}).Check(renewal, host); err != nil {
		t.Errorf("the CA a pod held before the renewal refuses the renewed certificate: %v", err)
	}
	remade, err := NewCA(renewal, host)
	if err != nil {
		t.Fatal(err)
	}
	remade, err = remade.IssueLeaf(renewal, host)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(remade.CA, m.CA) {
		t.Error("control: a CA made again has the old CA's bytes")
	}
	if err := (TLS{CA: m.CA, Cert: remade.Cert, Key: remade.Key}).Check(renewal, host); err == nil {
		t.Error("control: the old CA verifies a certificate a new CA signed")
	}
}

// CheckCA takes a CA whose key is its own and that a new serving certificate fits within, and
// refuses a CA key of another CA, a missing key, and a CA that ends within a certificate's life.
func TestCheckCARefusesACAThatCannotSign(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m, err := NewCA(now, "legion-acme-widgets.legion.svc")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewCA(now, "legion-acme-widgets.legion.svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CheckCA(now); err != nil {
		t.Fatalf("control: CheckCA of a new CA = %v, want nil", err)
	}
	for name, tc := range map[string]struct {
		m  TLS
		at time.Time
	}{
		"another CA's key":                    {TLS{CA: m.CA, CAKey: other.CAKey}, now},
		"no key":                              {TLS{CA: m.CA}, now},
		"a CA that ends within a leaf's life": {m, now.Add(caLife - leafLife + time.Hour)},
		"a CA that is not valid yet":          {m, now.Add(-2 * time.Hour)},
	} {
		if err := tc.m.CheckCA(tc.at); err == nil {
			t.Errorf("CheckCA of %s = nil, want a refusal", name)
		}
	}
}
