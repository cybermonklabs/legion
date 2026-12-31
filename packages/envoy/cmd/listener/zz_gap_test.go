package main

import (
	"bytes"
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func lateAnswers(t *testing.T, target string) (string, *atomic.Int64) {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	late := new(atomic.Int64)
	host := server.Host
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			hub, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() {
				_, _ = io.Copy(hub, client)
				_ = hub.Close()
			}()
			go func() {
				buf := make([]byte, 64<<10)
				for {
					n, err := hub.Read(buf)
					if bytes.Contains(buf[:n], []byte(`"seq":`)) {
						time.Sleep(time.Duration(late.Load()))
					}
					if n > 0 {
						if _, werr := client.Write(buf[:n]); werr != nil {
							break
						}
					}
					if err != nil {
						break
					}
				}
				_ = client.Close()
			}()
		}
	}()
	slow := *server
	slow.Host = listener.Addr().String()
	return slow.String(), late
}

//nolint:paralleltest // The two forms run one after the other.
func TestZZTheLeaseTestsWait(t *testing.T) {
	for _, form := range []string{"the record moved", "the holder heard"} {
		t.Run(form, func(t *testing.T) {
			uri := testnats.URL(t)
			slow, late := lateAnswers(t, uri)
			relay := testnats.StartStallRelay(t, slow)
			var logs lockedBuffer
			l := startOwnLease(t, []string{relay.URL()}, "pod-silent", &logs)
			kv := watchListenerState(t, uri)
			time.Sleep(200 * time.Millisecond)
			late.Store(int64(300 * time.Millisecond))
			_, before := readLease(t, kv)
			until := l.Status().ValidUntil
			awaitLeaseLogged(t, "the next renewal", 5*time.Second, &logs, func() bool {
				if form == "the holder heard" {
					return l.Status().ValidUntil.After(until)
				}
				_, entry := readLease(t, kv)
				renewed := entry.Revision() > before.Revision()
				before = entry
				return renewed
			})
			_, before = readLease(t, kv)
			relay.Stall()
			stalled := time.Now()
			late.Store(0)
			awaitLeaseLogged(t, "the record renewed twice", 10*time.Second, &logs, func() bool {
				record, entry := readLease(t, kv)
				return record.Holder == "pod-silent" && !record.Released && entry.Revision() >= before.Revision()+2
			})
			t.Logf("%s: lapsed %v, renewed twice after %s\n%s", form, strings.Contains(logs.String(), "listener lease lapsed"), time.Since(stalled), logs.String())
		})
	}
}
