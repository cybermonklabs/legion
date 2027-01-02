//go:build multiprocess

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// The controls of the rollout rehearsal, each a broker with one rule of the rollout taken out by the
// patch of its name in testdata/rollout.
const (
	faultStartRaises       = "start-raises-generation"
	faultEvidenceByAddress = "evidence-counts-by-address"
	faultIgnoresSwitch     = "operation-ignores-switch"
	faultKeepsMint         = "release-keeps-its-mint"
	faultHeldLockFree      = "held-lock-counts-as-free"
	faultAccessUncompared  = "access-settings-uncompared"
	faultActivatedUnread   = "activated-settings-unread"
)

// brokenBroker is the broker of fault. The test fails here unless the text the patch replaces is in
// its source exactly once, so a control never runs the unchanged broker. Bazel builds the binary from
// the same patch before the test (control_binary in bazel/controls.bzl) and lists it beside the
// package's other brokers (ENVOY_TEST_BINARIES); a go test builds it with that one file overlaid.
func brokenBroker(t *testing.T, fault string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "rollout", fault+".patch"))
	if err != nil {
		t.Fatal(err)
	}
	path, was, is := onePatch(t, fault, string(data))
	source := filepath.Join("..", "..", "..", "..", filepath.FromSlash(path))
	text, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("control %s: UNKNOWN whether it applies: its source cannot be read: %v", fault, err)
	}
	if n := strings.Count(string(text), was); n != 1 {
		t.Fatalf("control %s: %s holds the text it replaces %d times; want once:\n%s", fault, path, n, was)
	}
	command := cmdtest.Command{Name: "broker-" + fault}
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		original, err := filepath.Abs(source)
		if err != nil {
			t.Fatal(err)
		}
		overlay, err := json.Marshal(map[string]map[string]string{"Replace": {
			original: writeTempFile(t, filepath.Base(path), []byte(strings.Replace(string(text), was, is, 1))),
		}})
		if err != nil {
			t.Fatal(err)
		}
		command.Flags = []string{"-overlay", writeTempFile(t, "overlay.json", overlay)}
	}
	return cmdtest.BuildCommand(t, command)
}

// onePatch reads a patch of one hunk: the file it changes, from the repository's root, and the
// hunk's text before and after.
func onePatch(t *testing.T, fault, patch string) (path, was, is string) {
	t.Helper()
	hunks := 0
	for line := range strings.Lines(patch) {
		switch {
		case strings.HasPrefix(line, "--- a/"):
			path = strings.TrimSpace(strings.TrimPrefix(line, "--- a/"))
		case strings.HasPrefix(line, "+++ b/"):
		case strings.HasPrefix(line, "@@ "):
			hunks++
		case strings.HasPrefix(line, " "):
			was, is = was+line[1:], is+line[1:]
		case strings.HasPrefix(line, "-"):
			was += line[1:]
		case strings.HasPrefix(line, "+"):
			is += line[1:]
		default:
			t.Fatalf("control %s: its patch holds the line %q, which is no line of a hunk", fault, line)
		}
	}
	if path == "" || hunks != 1 || was == "" || was == is {
		t.Fatalf("control %s: its patch names the file %q and holds %d hunks; want one file, one hunk and a change", fault, path, hunks)
	}
	return path, was, is
}

// lossyDatabase carries one broker's database connections, and loses the answer of one commit: the
// server's to the transaction that wrote an activation's receipt. The commit has landed when lost
// closes, and the broker reads a connection that ended.
type lossyDatabase struct {
	url  string
	lost chan struct{}

	server string
	once   sync.Once
	mu     sync.Mutex
	open   []net.Conn
	closed bool
}

func newLossyDatabase(t *testing.T, databaseURL string) *lossyDatabase {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	if mode := parsed.Query().Get("sslmode"); mode != "disable" {
		t.Fatalf("the test database's URL sets sslmode %q; want disable, since this proxy reads the statements it carries", mode)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &lossyDatabase{lost: make(chan struct{}), server: parsed.Host}
	parsed.Host = listener.Addr().String()
	d.url = parsed.String()
	var carrying sync.WaitGroup
	carrying.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			carrying.Go(func() { d.carry(client) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		d.mu.Lock()
		d.closed = true
		for _, conn := range d.open {
			_ = conn.Close()
		}
		d.mu.Unlock()
		carrying.Wait()
	})
	return d
}

func (d *lossyDatabase) hold(conn net.Conn) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.open = append(d.open, conn)
	}
	return !d.closed
}

func (d *lossyDatabase) carry(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", d.server)
	if err != nil {
		return
	}
	defer server.Close()
	if !d.hold(client) || !d.hold(server) {
		return
	}
	var losing atomic.Bool
	var asked sync.WaitGroup
	asked.Go(func() {
		defer server.Close()
		receipt, commit := &spotted{text: []byte("insert into policy_activations")}, &spotted{text: []byte("commit\x00")}
		relay(server, client, func(read []byte) bool {
			// The receipt's insert is answered before the commit is sent, so one read never holds both.
			if receipt.seen {
				commit.in(read)
			} else {
				receipt.in(read)
			}
			if commit.seen {
				losing.Store(true)
			}
			return true
		})
	})
	landed := &spotted{text: []byte("COMMIT\x00")}
	relay(client, server, func(read []byte) bool {
		if !losing.Load() {
			return true
		}
		if landed.in(read); landed.seen {
			d.once.Do(func() { close(d.lost) })
			_ = client.Close()
		}
		return false
	})
	_ = client.Close()
	asked.Wait()
}

// relay copies from into to, but for the reads that passes answers false for.
func relay(to, from net.Conn, passes func([]byte) bool) {
	buffer := make([]byte, 64<<10)
	for {
		n, err := from.Read(buffer)
		if n > 0 && passes(buffer[:n]) {
			if _, err := to.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// spotted looks for text in a stream of reads, across the end of one and the start of the next.
type spotted struct {
	text, tail []byte
	seen       bool
}

func (s *spotted) in(read []byte) {
	s.tail = append(s.tail, read...)
	s.seen = s.seen || bytes.Contains(s.tail, s.text)
	s.tail = bytes.Clone(s.tail[max(0, len(s.tail)-len(s.text)+1):])
}
