package bus

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

type debugPipeDialer struct{ t *testing.T; began time.Time }

func (d *debugPipeDialer) Dial(string, string) (net.Conn, error) {
	client, server := net.Pipe()
	go d.serve(server)
	return client, nil
}

func (d *debugPipeDialer) serve(conn net.Conn) {
	logf := func(f string, a ...any) { fmt.Printf("DBG %6dms "+f+"\n", append([]any{time.Since(d.began).Milliseconds()}, a...)...) }
	if _, err := conn.Write([]byte(`INFO {"server_id":"pipe","version":"2.15.4","proto":1,"max_payload":1048576,"headers":true}` + "\r\n")); err != nil {
		logf("info write %v", err)
		return
	}
	logf("info written")
	lines := bufio.NewReader(conn)
	sids := map[string]string{}
	reply := ""
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			logf("read err %v", err)
			return
		}
		logf("read %q", strings.TrimSpace(line))
		switch fields := strings.Fields(line); {
		case len(fields) == 3 && fields[0] == "SUB":
			sids[fields[1]] = fields[2]
		case len(fields) == 4 && fields[0] == "PUB":
			reply = fields[2]
			p, err := lines.ReadString('\n')
			logf("payload %q %v", p, err)
		case len(fields) == 1 && fields[0] == "PING":
			answer := "PONG\r\n"
			if reply != "" {
				answer += fmt.Sprintf("MSG %s %s 8\r\nanswered\r\n", reply, sids[reply])
			}
			_, err := conn.Write([]byte(answer))
			logf("wrote %q %v", answer, err)
			if err != nil || reply != "" {
				logf("stop reading")
				return
			}
		}
	}
}

func TestDebugPipeStall(t *testing.T) {
	d := &debugPipeDialer{t: t, began: time.Now()}
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := nats.Connect("nats://127.0.0.1:4222", nats.SetCustomDialer(d), nats.WriteBufferSize(1), settings)
		fmt.Printf("DBG %6dms connect %v\n", time.Since(d.began).Milliseconds(), err)
		return nc, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		reply, err := DefiniteOn(ctx, dial, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			fmt.Printf("DBG %6dms call begins\n", time.Since(d.began).Milliseconds())
			m, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: "definite.pipe"})
			fmt.Printf("DBG %6dms call ends %v %v\n", time.Since(d.began).Milliseconds(), m != nil, err)
			return m, err
		})
		fmt.Printf("DBG %6dms DefiniteOn %v %v\n", time.Since(d.began).Milliseconds(), reply != nil, err)
	}()
	select {
	case <-done:
	case <-time.After(2500 * time.Millisecond):
		buf := make([]byte, 1<<22)
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(g, "nats-io") || strings.Contains(g, "envoy/internal/bus") {
				fmt.Println("DBGSTACK", g)
			}
		}
		<-done
	}
}
