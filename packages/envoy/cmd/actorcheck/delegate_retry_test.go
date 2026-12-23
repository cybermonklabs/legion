package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

func TestDelegationDoesNotResendProofAfterHTTP2Refusal(t *testing.T) {
	for _, mode := range []string{"refused_stream", "goaway"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCheckFixture(t)
			request := fixture.prove(t, remoteTarget)
			want, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var presentations atomic.Int32
			peerServer := httptest.NewUnstartedServer(http.NotFoundHandler())
			peerServer.EnableHTTP2 = true
			peerServer.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
				"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
					defer conn.Close()
					serveRefusingPeer(t, conn, mode, want, &presentations)
				},
			}
			peerServer.StartTLS()
			t.Cleanup(peerServer.Close)
			peerServer.Client().Timeout = 10 * time.Second
			s := fixture.service(t, []string{"https://relay.production.example"})
			s.http = noRedirects(peerServer.Client())
			s.delegates = map[string]peer{remoteOrigin: {
				url: peerServer.URL + checkPath, mappingIssuer: "cipher-actor:staging", account: fixedAccount(peerToken),
			}}
			w := requestCheck(t, s.handler(false), request, "")
			assertRefusal(t, w, http.StatusServiceUnavailable, "verification_unavailable")
			if got := presentations.Load(); got != 1 {
				t.Fatalf("peer received the complete proof %d times, want 1", got)
			}
		})
	}
}

func serveRefusingPeer(t *testing.T, conn *tls.Conn, mode string, want []byte, presentations *atomic.Int32) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Error(err)
		return
	}
	preface := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(conn, preface); err != nil || string(preface) != http2.ClientPreface {
		t.Errorf("read HTTP/2 client preface: %v", err)
		return
	}
	framer := http2.NewFramer(conn, conn)
	if err := framer.WriteSettings(); err != nil {
		t.Errorf("write HTTP/2 settings: %v", err)
		return
	}
	var body bytes.Buffer
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			return
		}
		switch frame := frame.(type) {
		case *http2.SettingsFrame:
			if !frame.IsAck() {
				if err := framer.WriteSettingsAck(); err != nil {
					t.Errorf("acknowledge HTTP/2 settings: %v", err)
					return
				}
			}
		case *http2.DataFrame:
			body.Write(frame.Data())
			if !frame.StreamEnded() {
				continue
			}
			if !bytes.Equal(body.Bytes(), want) {
				t.Error("peer received an incomplete or different delegated request")
				return
			}
			body.Reset()
			// Fault only after reading the proof, so the test cannot pass on a failed dial.
			if presentations.Add(1) > 1 {
				err = framer.WriteRSTStream(frame.Header().StreamID, http2.ErrCodeCancel)
			} else if mode == "goaway" {
				err = framer.WriteGoAway(0, http2.ErrCodeNo, nil)
			} else {
				err = framer.WriteRSTStream(frame.Header().StreamID, http2.ErrCodeRefusedStream)
			}
			if err != nil {
				t.Errorf("send peer fault: %v", err)
				return
			}
		}
	}
}
