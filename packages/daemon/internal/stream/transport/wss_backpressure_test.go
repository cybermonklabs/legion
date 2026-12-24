package transport

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/legion/daemon/internal/clock"
)

func TestWorkerStreamRefusesWrongHostname(t *testing.T) {
	t.Parallel()
	now := time.Now()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPub, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		DNSNames: []string{"localhost"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, leafPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := Upgrade(w, r, clock.Real()); err == nil {
			c.Close()
		}
	}))
	defer server.Close()
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	server.StartTLS()
	d := writeCA(t, caDER)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// The same endpoint, leaf and authority must work when the name matches.
	good, err := d.DialContext(t.Context(), "wss://"+net.JoinHostPort("localhost", port)+Path)
	if err != nil {
		t.Fatalf("matching hostname on the same TLS server: %v", err)
	}
	good.Close()
	bad, err := d.DialContext(t.Context(), "wss://"+net.JoinHostPort(host, port)+Path)
	if err == nil {
		bad.Close()
		t.Fatal("the trusted certificate was accepted for an address absent from its names")
	}
	var mismatch x509.HostnameError
	if !errors.As(err, &mismatch) || mismatch.Host != host {
		t.Fatalf("wrong hostname: want a certificate hostname error for %q, got %v", host, err)
	}
}

func TestWorkerStreamPongsSurviveSendBackpressure(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	deadline, _ := ctx.Deadline()
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		peer, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer peer.Close()
		accepted <- peer
		<-ctx.Done()
	}))
	defer server.Close()
	defer cancel()
	d := writeCA(t, server.Certificate().Raw)
	nc, err := d.DialContext(ctx, "wss://"+server.Listener.Addr().String()+Path)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	var peer *websocket.Conn
	select {
	case peer = <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept the worker stream")
	}
	if err := peer.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := nc.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	client := nc.(*conn)
	if err := client.raw.Conn.(*net.TCPConn).SetWriteBuffer(16 << 10); err != nil {
		t.Fatal(err)
	}
	if err := peer.NetConn().(*tls.Conn).NetConn().(*net.TCPConn).SetReadBuffer(64 << 10); err != nil {
		t.Fatal(err)
	}
	// A prepared message holds Gorilla's write lock throughout one transport
	// write, even though the message spans multiple WebSocket frames.
	const size = 2 << 20
	frame, err := websocket.NewPreparedMessage(websocket.BinaryMessage, make([]byte, size))
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- client.ws.WritePreparedMessage(frame) }()
	kind, body, err := peer.NextReader()
	if err != nil || kind != websocket.BinaryMessage {
		t.Fatalf("start of worker's large frame: type %d, %v", kind, err)
	}
	// Do not read from body until the client processes both incoming pings.
	// The frame is larger than both socket buffers, so the write cannot finish.
	const latestPing = "last ping under pressure"
	for _, ping := range []string{"first ping under pressure", latestPing} {
		if err := peer.WriteControl(websocket.PingMessage, []byte(ping), deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.SetWriteDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	const marker = "after the pings"
	if err := peer.WriteMessage(websocket.BinaryMessage, []byte(marker)); err != nil {
		t.Fatal(err)
	}
	var inbound [len(marker)]byte
	if _, err := io.ReadFull(nc, inbound[:]); err != nil || string(inbound[:]) != marker {
		t.Fatalf("worker read under backpressure = %q, %v", inbound, err)
	}
	select {
	case err := <-written:
		t.Fatalf("fixture did not hold a write under backpressure: %v", err)
	default:
	}
	if n, err := io.Copy(io.Discard, body); err != nil || n != size {
		t.Fatalf("drain the worker's large frame: %d/%d bytes, %v", n, size, err)
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker write did not finish after the peer drained it")
	}

	pong := make(chan struct{}, 1)
	peer.SetPongHandler(func(payload string) error {
		if payload == latestPing {
			pong <- struct{}{}
		}
		return nil
	})
	const after = "worker can still send"
	gotAfter := make(chan error, 1)
	go func() {
		kind, got, err := peer.ReadMessage()
		if err == nil && (kind != websocket.BinaryMessage || string(got) != after) {
			err = fmt.Errorf("new worker message after draining: type %d, payload %q", kind, got)
		}
		gotAfter <- err
		// The worker's pong may follow its new data frame.
		_, _, _ = peer.NextReader()
	}()
	if _, err := io.WriteString(nc, after); err != nil {
		t.Fatalf("new worker write after draining: %v", err)
	}
	select {
	case err := <-gotAfter:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("peer did not receive the new worker message")
	}
	pongTimeout := time.NewTimer(3 * time.Second)
	defer pongTimeout.Stop()
	select {
	case <-pong:
	case <-pongTimeout.C:
		t.Fatal("peer did not receive the matching pong after draining")
	}
}
