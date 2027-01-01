//go:build e2e

package daemon

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type rankExchange struct {
	status int
	body   []byte
}

type rankProxy struct {
	url  string
	mu   sync.Mutex
	rank []rankExchange
}

func (b *rankBoardRig) dispatchProxy() *rankProxy {
	proxy := newRankProxy(b.t, b.server.base)
	b.server.acceptProofsAt(proxy.url)
	return proxy
}

func newRankProxy(t *testing.T, base string) *rankProxy {
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	p := &rankProxy{}
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(upstream) }}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if !rankRequest(resp.Request) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		p.mu.Lock()
		p.rank = append(p.rank, rankExchange{status: resp.StatusCode, body: body})
		p.mu.Unlock()
		return nil
	}
	server := httptest.NewServer(proxy)
	p.url = server.URL
	t.Cleanup(server.Close)
	return p
}

func rankRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v2/projects/") && strings.HasSuffix(r.URL.Path, "/delivery-rank")
}

func (p *rankProxy) exchanges() []rankExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.rank)
}

func (p *deliveryRankProof) waitProjectSubject(js jetstream.JetStream, a *rankProject, project string) {
	name := "legion-go-" + a.cfg.Project + "-dispatch"
	subject := "notifications.dispatch.project." + project + ".project.updated"
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "durable "+name+" to hear "+subject, func() bool {
		consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			return false
		}
		return slices.Contains(consumer.CachedInfo().Config.FilterSubjects, subject)
	})
	p.note("%s listens to %s", name, subject)
}
