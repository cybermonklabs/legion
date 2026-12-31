package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

const tokenLimit = 500_000

const bytesPerToken = 2

type limiter struct {
	perMinute int
	now       func() time.Time
	wait      func(ctx context.Context, changed <-chan struct{}) error
	mu        sync.Mutex
	changed   chan struct{}
	spent     []spend
}

type spend struct {
	at     time.Time
	tokens int
	open   bool
}

func newLimiter(perMinute int) *limiter {
	return &limiter{perMinute: perMinute, now: time.Now, wait: waitForRoom, changed: make(chan struct{})}
}

func waitForRoom(ctx context.Context, changed <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
	case <-time.After(time.Second):
	}
	return nil
}

func (l *limiter) reserve(ctx context.Context, estimate int) (func(spent int, known bool), error) {
	for {
		l.mu.Lock()
		now := l.now()
		used := 0
		for _, s := range l.spent {
			if s.open || now.Sub(s.at) < time.Minute {
				used += s.tokens
			}
		}
		if used == 0 || used+estimate <= l.perMinute {
			index := len(l.spent)
			l.spent = append(l.spent, spend{at: now, tokens: estimate, open: true})
			l.mu.Unlock()
			return func(spent int, known bool) {
				l.mu.Lock()
				defer l.mu.Unlock()
				if !known {
					spent = estimate
				}
				l.spent[index] = spend{at: l.now(), tokens: spent}
				close(l.changed)
				l.changed = make(chan struct{})
			}, nil
		}
		changed := l.changed
		l.mu.Unlock()
		if err := l.wait(ctx, changed); err != nil {
			return nil, err
		}
	}
}

func (l *limiter) highestMinute() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	spent := slices.Clone(l.spent)
	slices.SortFunc(spent, func(a, b spend) int { return a.at.Compare(b.at) })
	highest, window, first := 0, 0, 0
	for _, s := range spent {
		window += s.tokens
		for s.at.Sub(spent[first].at) >= time.Minute {
			window -= spent[first].tokens
			first++
		}
		highest = max(highest, window)
	}
	return highest, len(spent)
}

func reservation(requestBytes, answerTokens int) int {
	return requestBytes/bytesPerToken + max(answerTokens, 1000)
}

func estimateTokens(body []byte) int {
	var request struct {
		MaxTokens           int `json:"max_tokens"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	}
	_ = json.Unmarshal(body, &request)
	return reservation(len(body), max(request.MaxTokens, request.MaxCompletionTokens))
}

type chatProxy struct {
	server   *http.Server
	listener net.Listener
	upstream *url.URL
}

func startChatProxy(upstream *url.URL, limits *limiter, dir string) (*chatProxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the chat proxy: %w", err)
	}
	calls, err := os.OpenFile(filepath.Join(dir, "chat-calls.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	var logMu sync.Mutex
	logCall := func(line string) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintln(calls, time.Now().UTC().Format(time.RFC3339Nano), line)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.URL.Path, r.Out.URL.RawPath = upstream.Path+r.In.URL.Path, ""
			r.Out.Host = upstream.Host
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logCall("the call did not reach the chat model: " + err.Error())
			http.Error(w, "the chat proxy could not reach the chat model", http.StatusBadGateway)
		},
	}
	p := &chatProxy{listener: listener, upstream: upstream}
	p.server = &http.Server{ReadHeaderTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the call: "+err.Error(), http.StatusBadRequest)
			return
		}
		started := time.Now()
		done, err := limits.reserve(r.Context(), estimateTokens(body))
		if err != nil {
			http.Error(w, "the call ended before the limiter let it through", http.StatusServiceUnavailable)
			return
		}
		waited := time.Since(started)
		counter := &usageCounter{}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		writer := &countingWriter{ResponseWriter: w, counter: counter, status: http.StatusOK}
		proxy.ServeHTTP(writer, r)
		tokens := counter.total()
		done(tokens, tokens > 0 || writer.status == http.StatusTooManyRequests)
		line := fmt.Sprintf("status=%d ms=%d waited_ms=%d tokens=%d request_bytes=%d answer_bytes=%d",
			writer.status, time.Since(started).Milliseconds(), waited.Milliseconds(), tokens, len(body), writer.written)
		if writer.status >= 300 || tokens == 0 {
			line += " answer=" + strconv.Quote(string(writer.head))
		}
		logCall(line)
	})}
	go func() { _ = p.server.Serve(listener) }()
	return p, nil
}

func (p *chatProxy) endpoint() string {
	return "http://" + p.listener.Addr().String()
}

func (p *chatProxy) close() {
	_ = p.server.Close()
}

type countingWriter struct {
	http.ResponseWriter
	counter *usageCounter
	status  int
	written int
	head    []byte
}

func (c *countingWriter) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *countingWriter) Write(data []byte) (int, error) {
	c.counter.read(data)
	c.written += len(data)
	if len(c.head) < 600 {
		c.head = append(c.head, data[:min(len(data), 600-len(c.head))]...)
	}
	return c.ResponseWriter.Write(data)
}

func (c *countingWriter) Flush() {
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

type usageCounter struct {
	mu      sync.Mutex
	pending []byte
	input   int
	output  int
}

func (u *usageCounter) read(data []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pending = append(u.pending, data...)
	for {
		i := bytes.IndexByte(u.pending, '\n')
		if i < 0 {
			break
		}
		u.line(u.pending[:i])
		u.pending = u.pending[i+1:]
	}
}

type anthropicUsage struct {
	Input       int `json:"input_tokens"`
	CacheWrite  int `json:"cache_creation_input_tokens"`
	CacheRead   int `json:"cache_read_input_tokens"`
	Output      int `json:"output_tokens"`
	Prompt      int `json:"prompt_tokens"`
	Completion  int `json:"completion_tokens"`
	TotalTokens int `json:"total_tokens"`
}

func (u *usageCounter) line(line []byte) {
	line = bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return
	}
	var answer struct {
		Usage   *anthropicUsage `json:"usage"`
		Message struct {
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &answer) != nil {
		return
	}
	for _, usage := range []*anthropicUsage{answer.Message.Usage, answer.Usage} {
		if usage == nil {
			continue
		}
		if in := usage.Input + usage.CacheWrite + usage.CacheRead + usage.Prompt; in > 0 {
			u.input = in
		}
		if out := max(usage.Output, usage.Completion); out > 0 {
			u.output = out
		}
		if usage.TotalTokens > u.input+u.output {
			u.input = usage.TotalTokens - u.output
		}
	}
}

func (u *usageCounter) total() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.pending) > 0 {
		u.line(u.pending)
		u.pending = nil
	}
	return u.input + u.output
}

func selfSigned() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "going-eval stand-in"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(72 * time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
