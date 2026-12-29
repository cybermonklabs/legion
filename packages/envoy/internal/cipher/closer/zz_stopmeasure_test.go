package closer_test

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(err error) {
	if err != nil {
		panic(err)
	}
}

func port() int {
	l := must(net.Listen("tcp", "127.0.0.1:0"))
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type got struct {
	n    int
	sent time.Time
	at   time.Time
}

func TestStopMeasure(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "nats-server")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/nats-io/nats-server/v2").CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	uname, _ := os.ReadFile("/proc/version")
	fmt.Println(string(uname))
	for _, f := range []string{"tcp_rmem", "tcp_wmem"} {
		v, _ := os.ReadFile("/proc/sys/net/ipv4/" + f)
		fmt.Print(f, " ", string(v))
	}
	for _, r := range []struct {
		mode string
		rate int
	}{{"core", 100}, {"core", 2000}, {"pull", 20}, {"pull", 100}, {"pull", 20}} {
		measure(bin, r.mode, r.rate)
	}
	t.Fatal("printed")
}

func measure(server, mode string, rate int) {
	size, stop, end := 1024, 30*time.Second, 5*time.Second

	dir := must(os.MkdirTemp("", "stop"))
	defer os.RemoveAll(dir)
	var clients, routes [3]int
	for i := range 3 {
		clients[i], routes[i] = port(), port()
	}
	var cmds [3]*exec.Cmd
	for i := range 3 {
		conf := fmt.Sprintf(`server_name: n%d
listen: "127.0.0.1:%d"
jetstream { store_dir: %q }
accounts {
  A { jetstream: enabled, users: [ { user: "session/one", password: x }, { user: pub, password: x } ] }
  SYS { users: [ { user: sys, password: x } ] }
}
system_account: SYS
cluster { name: c, listen: "127.0.0.1:%d", no_advertise: true, routes: [ "nats://127.0.0.1:%d", "nats://127.0.0.1:%d", "nats://127.0.0.1:%d" ] }
`, i+1, clients[i], filepath.Join(dir, fmt.Sprint(i)), routes[i], routes[0], routes[1], routes[2])
		file := filepath.Join(dir, fmt.Sprintf("n%d.conf", i+1))
		ok(os.WriteFile(file, []byte(conf), 0o600))
		cmds[i] = exec.Command(server, "-c", file, "-l", filepath.Join(dir, fmt.Sprintf("n%d.log", i+1)))
		ok(cmds[i].Start())
	}
	defer func() {
		for _, c := range cmds {
			c.Process.Signal(syscall.SIGCONT)
			c.Process.Kill()
			c.Wait()
		}
	}()
	dial := func(i int, user string, o ...nats.Option) *nats.Conn {
		for range 200 {
			nc, err := nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", clients[i]), append(o, nats.UserInfo(user, "x"), nats.NoReconnect(), nats.PingInterval(5*time.Minute))...)
			if err == nil {
				return nc
			}
			time.Sleep(100 * time.Millisecond)
		}
		panic("no server")
	}
	pub := dial(1, "pub")
	js := must(pub.JetStream(nats.MaxWait(5 * time.Second)))
	leader := ""
	if mode == "pull" {
		for {
			_, err := js.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"mail"}, Replicas: 3})
			if err == nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		must(js.AddConsumer("S", &nats.ConsumerConfig{Durable: "C", AckPolicy: nats.AckExplicitPolicy, MaxAckPending: 1024, Replicas: 3}))
		for {
			info, err := js.ConsumerInfo("S", "C")
			s, serr := js.StreamInfo("S")
			if err == nil && serr == nil && info.Cluster.Leader != "" && info.Cluster.Leader != "n1" && s.Cluster.Leader != "n1" && s.Cluster.Leader != "" {
				leader = "stream " + s.Cluster.Leader + ", consumer " + info.Cluster.Leader
				break
			}
			if err == nil && info.Cluster.Leader == "n1" {
				pub.Request("$JS.API.CONSUMER.LEADER.STEPDOWN.S.C", nil, time.Second)
			}
			if serr == nil && s.Cluster.Leader == "n1" {
				pub.Request("$JS.API.STREAM.LEADER.STEPDOWN.S", nil, time.Second)
			}
			time.Sleep(500 * time.Millisecond)
		}
	} else {
		time.Sleep(2 * time.Second)
	}

	var mu sync.Mutex
	var received []got
	var closedAt time.Time
	session := dial(0, "session/one", nats.ClosedHandler(func(*nats.Conn) { mu.Lock(); closedAt = time.Now(); mu.Unlock() }))
	take := func(m *nats.Msg) {
		if len(m.Data) < 16 {
			return
		}
		g := got{n: int(binary.BigEndian.Uint64(m.Data)), sent: time.Unix(0, int64(binary.BigEndian.Uint64(m.Data[8:]))), at: time.Now()}
		mu.Lock()
		received = append(received, g)
		mu.Unlock()
		if m.Reply != "" {
			m.Ack()
		}
	}
	if mode == "pull" {
		inbox := session.NewInbox()
		must(session.Subscribe(inbox, take))
		ok(session.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.S.C", inbox, []byte(`{"batch":1024,"expires":120000000000}`)))
	} else {
		must(session.Subscribe("mail", take))
	}
	ok(session.Flush())
	time.Sleep(time.Second)

	var stopPub atomic.Bool
	var sentCount atomic.Int64
	pubDone := make(chan struct{})
	go func() {
		defer close(pubDone)
		tick := time.NewTicker(time.Second / time.Duration(rate))
		defer tick.Stop()
		data := make([]byte, size)
		for n := 1; !stopPub.Load(); n++ {
			<-tick.C
			binary.BigEndian.PutUint64(data, uint64(n))
			binary.BigEndian.PutUint64(data[8:], uint64(time.Now().UnixNano()))
			if mode == "pull" {
				_, err := js.PublishAsync("mail", append([]byte(nil), data...))
				if err != nil {
					fmt.Println("publish", err)
				}
			} else {
				ok(pub.Publish("mail", data))
			}
			pub.Flush()
			sentCount.Add(1)
		}
	}()

	own, other := dial(0, "sys"), dial(1, "sys")
	time.Sleep(2 * time.Second)
	t0 := time.Now()
	ok(cmds[0].Process.Signal(syscall.SIGSTOP))
	since := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return fmt.Sprintf("%.4fs", t.Sub(t0).Seconds())
	}
	ended := t0.Add(end)
	var asked, answers int
	var firstAnswer, firstKick, kicked time.Time
	var via string
	var amu sync.Mutex
	look := func(nc *nats.Conn, name string) {
		inbox := nc.NewInbox()
		must(nc.Subscribe(inbox, func(m *nats.Msg) {
			now := time.Now()
			var a struct {
				Server struct{ ID string }
				Data   struct {
					Connections []struct {
						CID  uint64 `json:"cid"`
						User string `json:"authorized_user"`
					} `json:"connections"`
				}
			}
			ok(json.Unmarshal(m.Data, &a))
			amu.Lock()
			answers++
			first := firstAnswer.IsZero()
			if first {
				firstAnswer, via = now, name
			}
			amu.Unlock()
			for _, c := range a.Data.Connections {
				if c.User != "session/one" {
					continue
				}
				amu.Lock()
				if firstKick.IsZero() {
					firstKick = time.Now()
				}
				amu.Unlock()
				r := nc.NewInbox()
				must(nc.Subscribe(r, func(*nats.Msg) {
					amu.Lock()
					if kicked.IsZero() {
						kicked = time.Now()
					}
					amu.Unlock()
				}))
				ok(nc.PublishRequest("$SYS.REQ.SERVER."+a.Server.ID+".KICK", r, []byte(fmt.Sprintf(`{"cid":%d}`, c.CID))))
			}
		}))
		ok(nc.PublishRequest("$SYS.REQ.SERVER.PING.CONNZ", inbox, []byte(`{"server_name":"n1","exact_match":true,"auth":true,"limit":1000000}`)))
		_ = nc.FlushTimeout(200 * time.Millisecond)
	}
	time.Sleep(time.Until(ended))
	resume := t0.Add(stop)
	resumed := make(chan time.Time, 1)
	go func() {
		time.Sleep(time.Until(resume))
		at := time.Now()
		ok(cmds[0].Process.Signal(syscall.SIGCONT))
		resumed <- at
	}()
	for time.Now().Before(resume.Add(4 * time.Second)) {
		next := time.Now().Add(2 * time.Second)
		look(own, "own")
		asked++
		time.Sleep(time.Second)
		look(other, "other")
		asked++
		time.Sleep(time.Until(next))
	}
	at := <-resumed
	stopPub.Store(true)
	<-pubDone
	time.Sleep(time.Second)

	mu.Lock()
	defer mu.Unlock()
	sort.Slice(received, func(i, j int) bool { return received[i].at.Before(received[j].at) })
	var afterEnd, afterEndBeforeAnswer, afterAnswer, duringStop int
	var last, lastSent, firstBack time.Time
	for _, g := range received {
		if g.at.After(at) && firstBack.IsZero() {
			firstBack = g.at
		}
		if g.sent.After(t0) && g.sent.Before(at) {
			duringStop++
		}
		if g.sent.After(ended) {
			afterEnd++
			if g.at.Before(firstAnswer) {
				afterEndBeforeAnswer++
			} else {
				afterAnswer++
			}
			last, lastSent = g.at, g.sent
		}
	}
	fmt.Printf("mode=%s rate=%d/s size=%d %s\n", mode, rate, size, leader)
	fmt.Printf("  stopped 0s, right ended %s, went on %s\n", since(ended), since(at))
	fmt.Printf("  session got %d messages sent in the stop, %d of them or later sent AFTER the end (%d before the first answer to the closer, %d after it)\n", duringStop, afterEnd, afterEndBeforeAnswer, afterAnswer)
	fmt.Printf("  first message after going on %s; last message sent after the end came %s (sent %s)\n", since(firstBack), since(last), since(lastSent))
	fmt.Printf("  questions %d, answers %d, first answer %s via %s, kick sent %s, kick answered %s, session closed %s\n", asked, answers, since(firstAnswer), via, since(firstKick), since(kicked), since(closedAt))
	for i := range 3 {
		log := string(must(os.ReadFile(filepath.Join(dir, fmt.Sprintf("n%d.log", i+1)))))
		for _, line := range strings.Split(log, "\n") {
			if strings.Contains(line, "Slow") || strings.Contains(line, "Stale") || strings.Contains(line, "deadline") {
				fmt.Printf("  n%d: %s\n", i+1, line)
			}
		}
	}
}
