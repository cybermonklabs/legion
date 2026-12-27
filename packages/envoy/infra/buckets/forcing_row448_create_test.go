package buckets

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// row448CreateDelay is row found-rows-2-md 448's forced mode for create_test.go:141: the racer of
// TestACreateMetByAnIdenticalCreateSaysWhatTheServerAnswered reaches the hub through a relay that
// holds each $JS.API.STREAM.CREATE request 8 s before passing it on, so the hub's answer to the
// racer's create comes 8 s late. The same bytes run at the base and the head; nothing the product
// decides reads it.
const row448CreateDelay = 8 * time.Second

func row448RacerURL(t *testing.T, uri string) string {
	t.Helper()
	if !strings.HasPrefix(t.Name(), "TestACreateMetByAnIdenticalCreateSaysWhatTheServerAnswered") {
		return uri
	}
	server, err := url.Parse(uri)
	if err != nil || server.Host == "" {
		t.Fatalf("ROW448 FORCING: read the hub's URL %q: %v", uri, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ROW448 FORCING: listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Logf("ROW448 FORCING: the racer's stream creates reach %s %s late", server.Host, row448CreateDelay)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			hub, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() {
				_, _ = io.Copy(client, hub)
				_ = client.Close()
				_ = hub.Close()
			}()
			go row448Delaying(client, hub)
		}
	}()
	return "nats://" + listener.Addr().String()
}

func row448Delaying(client, hub net.Conn) {
	defer func() {
		_ = client.Close()
		_ = hub.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		publish := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
		if !publish {
			if _, err := io.WriteString(hub, line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		if strings.HasPrefix(fields[1], "$JS.API.STREAM.CREATE.") {
			time.Sleep(row448CreateDelay)
		}
		if _, err := io.WriteString(hub, line); err != nil {
			return
		}
		if _, err := hub.Write(payload); err != nil {
			return
		}
	}
}
