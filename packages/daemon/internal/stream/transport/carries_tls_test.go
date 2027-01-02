package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// recordingProxy is a TCP proxy, as the egress gateway's passthrough rule is: it forwards every
// byte between one client and the backend and records each direction.
type recordingProxy struct {
	listener net.Listener
	done     chan struct{}
	mu       sync.Mutex
	toServer bytes.Buffer
	toClient bytes.Buffer
}

func newRecordingProxy(t *testing.T, backend string) *recordingProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &recordingProxy{listener: ln, done: make(chan struct{})}
	t.Cleanup(func() { ln.Close() })
	go func() {
		defer close(p.done)
		client, err := ln.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		server, err := net.Dial("tcp", backend)
		if err != nil {
			return
		}
		defer server.Close()
		copyTo := func(dst net.Conn, src net.Conn, record *bytes.Buffer) {
			buf := make([]byte, 32<<10)
			for {
				n, err := src.Read(buf)
				if n > 0 {
					p.mu.Lock()
					record.Write(buf[:n])
					p.mu.Unlock()
					if _, werr := dst.Write(buf[:n]); werr != nil {
						break
					}
				}
				if err != nil {
					break
				}
			}
			if tcp, ok := dst.(*net.TCPConn); ok {
				_ = tcp.CloseWrite()
			}
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); copyTo(client, server, &p.toClient) }()
		copyTo(server, client, &p.toServer)
		wg.Wait()
	}()
	return p
}

// records waits for the proxied connection to end and returns what went each way.
func (p *recordingProxy) records(t *testing.T) (toServer, toClient []byte) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the proxied connection did not end within 10 seconds of the stream's close")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return bytes.Clone(p.toServer.Bytes()), bytes.Clone(p.toClient.Bytes())
}

// TLS record content types (RFC 8446, section 5.1).
const (
	recordChangeCipherSpec = 20
	recordAlert            = 21
	recordHandshake        = 22
	recordApplicationData  = 23
	maxRecordBody          = 1<<14 + 2048
)

// tlsOnly reports each way in which one direction's bytes are not a TLS handshake and TLS records
// only: a byte that is no part of a record, a first record that is not the handshake message that
// opens this direction (ClientHello 1 to the server, ServerHello 2 to the client), no
// application_data record at all, or a secret's bytes in the clear anywhere in the record or in
// the payloads of plain WebSocket frames there, once unmasked (a launcher masks each frame it
// sends, RFC 6455 section 5.3, with a key that is in the clear beside it).
func tlsOnly(direction string, record []byte, opening byte, secrets map[string][]byte) error {
	var problems []error
	quote := func(at int) string {
		end := min(len(record), at+48)
		return fmt.Sprintf("%q", record[at:end])
	}
	appData := 0
	for at, first := 0, true; at < len(record); first = false {
		if len(record)-at < 5 {
			problems = append(problems, fmt.Errorf("%s: %d bytes at offset %d are no whole TLS record header: %s", direction, len(record)-at, at, quote(at)))
			break
		}
		kind, major, minor, length := record[at], record[at+1], record[at+2], int(binary.BigEndian.Uint16(record[at+3:at+5]))
		if kind < recordChangeCipherSpec || kind > recordApplicationData || major != 3 || minor < 1 || minor > 4 || length > maxRecordBody {
			problems = append(problems, fmt.Errorf("%s: the bytes at offset %d are no TLS record: %s", direction, at, quote(at)))
			break
		}
		if at+5+length > len(record) {
			problems = append(problems, fmt.Errorf("%s: the TLS record at offset %d of %d bytes runs past the end of the record", direction, at, length))
			break
		}
		if first && (kind != recordHandshake || length == 0 || record[at+5] != opening) {
			problems = append(problems, fmt.Errorf("%s: the first TLS record is of type %d, opening with message %d, want a handshake record that opens with message %d",
				direction, kind, record[min(at+5, len(record)-1)], opening))
		}
		if kind == recordApplicationData {
			appData++
		}
		at += 5 + length
	}
	if appData == 0 {
		problems = append(problems, fmt.Errorf("%s: no TLS application_data record, so no frame crossed the proxy inside TLS", direction))
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if at := bytes.Index(record, secrets[name]); at >= 0 {
			problems = append(problems, fmt.Errorf("%s: %s is in the clear at offset %d: %s", direction, name, at, quote(at)))
		} else if payloads := webSocketPayloads(record); bytes.Contains(payloads, secrets[name]) {
			problems = append(problems, fmt.Errorf("%s: %s is in the clear in the WebSocket frames, once unmasked", direction, name))
		}
	}
	return errors.Join(problems...)
}

// webSocketPayloads is the payload of each whole plain WebSocket frame after an HTTP upgrade
// request or response at the start of record, unmasked, in order; or nothing when record opens
// with no HTTP message.
func webSocketPayloads(record []byte) []byte {
	if !bytes.HasPrefix(record, []byte("GET ")) && !bytes.HasPrefix(record, []byte("HTTP/")) {
		return nil
	}
	end := bytes.Index(record, []byte("\r\n\r\n"))
	if end < 0 {
		return nil
	}
	var payloads []byte
	for rest := record[end+4:]; len(rest) >= 2; {
		masked, length, at := rest[1]&0x80 != 0, uint64(rest[1]&0x7f), 2
		switch length {
		case 126:
			if len(rest) < at+2 {
				return payloads
			}
			length, at = uint64(binary.BigEndian.Uint16(rest[at:])), at+2
		case 127:
			if len(rest) < at+8 {
				return payloads
			}
			length, at = binary.BigEndian.Uint64(rest[at:]), at+8
		}
		key := []byte{0, 0, 0, 0} // an unmasked frame's payload is its bytes
		if masked {
			if len(rest) < at+4 {
				return payloads
			}
			key, at = rest[at:at+4], at+4
		}
		if uint64(len(rest)-at) < length {
			return payloads
		}
		payload := bytes.Clone(rest[at : at+int(length)])
		for i := range payload {
			payload[i] ^= key[i%4]
		}
		payloads = append(payloads, payload...)
		rest = rest[at+int(length):]
	}
	return payloads
}

// workerFrames is one launcher hello and the daemon's adoption in answer, each with a credential:
// the launcher's actor token and the provision token of the adoption.
type workerFrames struct {
	hello    shimwire.LauncherHello
	adoption shimwire.LauncherAdopt
}

func newWorkerFrames(t *testing.T) workerFrames {
	t.Helper()
	secret := func(prefix string) string {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return prefix + hex.EncodeToString(b)
	}
	return workerFrames{
		hello: shimwire.LauncherHello{Token: secret("actor-token-"), Sandbox: "legion-208-abcdefgh", PodUID: "uid-208",
			Role: "tester", LauncherID: "launcher-208"},
		adoption: shimwire.LauncherAdopt{ID: "adopt-1", Issue: "LEGION-208", Actor: true,
			Provision: map[string]string{"provision-token": secret("ghs_provision_")}},
	}
}

// secrets are what no byte of the proxy's record may hold in the clear: each frame's text and
// each credential.
func (f workerFrames) secrets() map[string][]byte {
	return map[string][]byte{
		"the launcher's actor token":                   []byte(f.hello.Token),
		"the adoption's provision token":               []byte(f.adoption.Provision["provision-token"]),
		"the frame type " + shimwire.TypeLauncherHello: []byte(shimwire.TypeLauncherHello),
		"the frame text of the adoption":               []byte(`"issue":"LEGION-208"`),
	}
}

// serve is the daemon's end: it reads the launcher's hello, checks its token, and answers with the
// adoption.
func (f workerFrames) serve(c net.Conn) error {
	defer c.Close()
	line, err := shimwire.NewReader(c).ReadLine()
	if err != nil {
		return fmt.Errorf("read the hello: %w", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return fmt.Errorf("decode the hello: %w", err)
	}
	if hello, ok := frame.(shimwire.LauncherHello); !ok || hello.Token != f.hello.Token {
		return fmt.Errorf("the daemon read %T %+v, want the launcher's hello with its token", frame, frame)
	}
	if err := shimwire.NewWriter(c).WriteFrame(f.adoption); err != nil {
		return fmt.Errorf("write the adoption: %w", err)
	}
	_, _ = io.Copy(io.Discard, c)
	return nil
}

// talk is the launcher's end: it says hello and reads the daemon's adoption.
func (f workerFrames) talk(c net.Conn) error {
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if err := shimwire.NewWriter(c).WriteFrame(f.hello); err != nil {
		return fmt.Errorf("write the hello: %w", err)
	}
	line, err := shimwire.NewReader(c).ReadLine()
	if err != nil {
		return fmt.Errorf("read the adoption: %w", err)
	}
	if !bytes.Contains(line, []byte(f.adoption.Provision["provision-token"])) {
		return fmt.Errorf("the launcher read %q, want the daemon's adoption", line)
	}
	return nil
}

// v-worker-stream, the CI block on INFRA-9380/l5-actor-runtime: a launcher and its daemon talk
// through a TCP proxy that records every byte, as the egress gateway's passthrough rule forwards
// them. The launcher dials by the WSS dialer a launcher builds (NewDial's), trusting only the
// daemon's CA, and the daemon takes the stream by Upgrade. The launcher says hello with its actor
// token and the daemon answers with an adoption that holds a provision token. Each direction of
// the record is a TLS handshake and TLS records only, with application data, and holds no frame
// text and no credential. The control row is a launcher that dials the daemon by plain WebSocket,
// through the same proxy: its record holds the frame text and both credentials, and tlsOnly finds
// them. The plant is a WSS dialer that dials by plain WebSocket, which puts its upgrade request in
// the clear in the record.
func TestTheWorkerStreamCarriesOnlyTLSThroughAPassthroughProxy(t *testing.T) {
	t.Parallel()
	t.Run("a WSS stream through a passthrough proxy", func(t *testing.T) {
		t.Parallel()
		frames := newWorkerFrames(t)
		served := make(chan error, 1)
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := Upgrade(w, r, clock.Real())
			if err != nil {
				served <- err
				return
			}
			served <- frames.serve(c)
		}))
		defer server.Close()
		proxy := newRecordingProxy(t, server.Listener.Addr().String())
		dial := writeCA(t, server.Certificate().Raw)
		c, dialErr := dial.DialContext(t.Context(), "wss://"+proxy.listener.Addr().String()+Path)
		var talkErr error
		if dialErr == nil {
			talkErr = frames.talk(c)
			c.Close()
		}
		toServer, toClient := proxy.records(t)
		if err := errors.Join(tlsOnly("launcher to daemon", toServer, 1, frames.secrets()), tlsOnly("daemon to launcher", toClient, 2, frames.secrets())); err != nil {
			t.Fatalf("the proxy's record is not TLS only:\n%v", err)
		}
		if dialErr != nil || talkErr != nil {
			t.Fatalf("the launcher's WSS stream through the proxy: dial %v, exchange %v", dialErr, talkErr)
		}
		select {
		case err := <-served:
			if err != nil {
				t.Fatalf("the daemon's end: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the daemon's end did not finish")
		}
	})
	t.Run("control: a plain WebSocket stream through the same proxy", func(t *testing.T) {
		t.Parallel()
		frames := newWorkerFrames(t)
		served := make(chan error, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := &hijacker{ResponseWriter: w}
			ws, err := (&websocket.Upgrader{}).Upgrade(h, r, nil)
			if err != nil {
				served <- err
				return
			}
			served <- frames.serve(wrap(ws, h.raw, clock.Real()))
		}))
		defer server.Close()
		proxy := newRecordingProxy(t, server.Listener.Addr().String())
		var raw *writeBound
		dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			nc, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			raw = &writeBound{Conn: nc}
			return raw, nil
		}}
		ws, resp, err := dialer.DialContext(t.Context(), "ws://"+proxy.listener.Addr().String()+Path, nil)
		if resp != nil {
			resp.Body.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		c := wrap(ws, raw, clock.Real())
		if err := frames.talk(c); err != nil {
			t.Fatal(err)
		}
		c.Close()
		if err := <-served; err != nil {
			t.Fatal(err)
		}
		toServer, toClient := proxy.records(t)
		err = errors.Join(tlsOnly("launcher to daemon", toServer, 1, frames.secrets()), tlsOnly("daemon to launcher", toClient, 2, frames.secrets()))
		for _, want := range []string{
			"launcher to daemon: the bytes at offset 0 are no TLS record",
			"launcher to daemon: the launcher's actor token is in the clear",
			"launcher to daemon: the frame type " + shimwire.TypeLauncherHello + " is in the clear",
			"daemon to launcher: the adoption's provision token is in the clear",
			"daemon to launcher: the frame text of the adoption is in the clear",
		} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("tlsOnly of a plain WebSocket stream = %v, want it to say %q", err, want)
			}
		}
	})
}
