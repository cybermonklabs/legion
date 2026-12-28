//go:build catchupload

package loadrun

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// TestFullReturn has servers come back whose signs show at made-up times, first of all one that NATS calls current
// long before its files hold the mailbox. A server is back with its files and with nothing else.
func TestFullReturn(t *testing.T) {
	const never = time.Duration(0)
	for _, row := range []struct {
		name                             string
		current, files, healthy, logSays time.Duration
		holds                            bool
		// took is how long the program waits, and shown how many of the signs it saw.
		took  time.Duration
		shown int
	}{
		{"current long before its files", time.Second, 7 * time.Minute, 12 * time.Minute, 6 * time.Minute, true, 12 * time.Minute, 4},
		{"files that come too late", time.Second, 31 * time.Minute, never, never, false, 30 * time.Minute, 1},
		{"files that never come, with every other sign", time.Second, never, time.Minute, time.Minute, false, 30 * time.Minute, 3},
		{"a log that says nothing", time.Second, 5 * time.Second, 10 * time.Second, never, true, 2*time.Minute + 10*time.Second, 3},
		{"health that never comes", time.Second, 5 * time.Second, never, 5 * time.Second, true, 30 * time.Minute, 3},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := fullRulesRun(t)
			r.c.Return = fullReturnWithin
			began := time.Now()
			after := func(wait time.Duration) func(context.Context) bool {
				return func(context.Context) bool { return wait != never && time.Since(began) >= wait }
			}
			back := fullReturned{stopped: began, started: began}
			back.at = awaitSigns(t.Context(), r.c.Return, fullSigns(after(row.current), after(row.files), after(row.healthy), after(row.logSays)), func(string) {})
			back.waited = time.Now()
			if took := time.Since(began); took != row.took || len(back.at) != row.shown || back.holds() != row.holds {
				t.Errorf("%s: waited %s and saw %v, holds %t; want %s, %d signs and %t", row.name, took, back.at, back.holds(), row.took, row.shown, row.holds)
			}
			r.judgeReturn("7", row.name, back)
			missed := 1
			if row.holds {
				missed = 0
			}
			if got := r.failed("7"); len(got) != missed {
				t.Errorf("%s: %d misses, want %d: %+v", row.name, len(got), missed, got)
			}
		})
	}
}

// TestFullLeadBy has n2 take the place of n1 and give it back. The leaders of a sound run stay as they are.
func TestFullLeadBy(t *testing.T) {
	r := fullRulesRun(t)
	for _, row := range []struct {
		server int
		member string
		behind int
	}{{1, "n2", 1}, {0, "n1", 0}} {
		r.leadBy(row.server)
		got := r.config.leaders
		if r.lead != row.server || r.config.behind != row.behind || got[plainMail] != row.member || got[plainPosition] != row.member || got[plainMessages] != "n2" || got[fullFanout] != "n3" {
			t.Errorf("led by %s: server %d, %d behind, %v", row.member, r.lead, r.config.behind, got)
		}
	}
	if fullLeaders[plainMail] != "n1" {
		t.Errorf("the leaders of a sound run have changed: %v", fullLeaders)
	}
}

// TestFullLastOf reads the end of a store whose newest block holds no copy yet, and then one that is cut.
func TestFullLastOf(t *testing.T) {
	dir := t.TempDir()
	write := func(index int, messages ...[]byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(index)+".blk"), slices.Concat(messages...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, number uint64) {
		t.Helper()
		if last, err := fullLastOf(dir); err != nil || last != number {
			t.Errorf("%s: the store ends at %d, %v, want %d", what, last, err, number)
		}
	}
	copied := func(number uint64) []byte { return fullMessageBytes(number, "mail.present000001.aa", "", "hello") }
	want("no block", 0)
	write(9, copied(1), copied(2))
	write(10, fullMessageBytes(3|1<<63, "", "", "removed"))
	want("a newest block without a copy", 2)
	write(10, copied(3), copied(4)[:40])
	want("a newest copy that is cut", 3)
}

// TestFullLeadAgain has n1 come back with files that come to copy 5 as those of n2 do, and that differ before that or
// not. What lies behind copy 5 was stored while the files were read, or dropped before copy 3.
func TestFullLeadAgain(t *testing.T) {
	copied := func(number uint64, message string) []byte {
		return fullMessageBytes(number, fullMailPrefix+"present000001.aa", "NATS/1.0\r\n"+fullFromHeader+": log/"+message+"\r\n"+fullBeforeHeader+": 1\r\n\r\n", "hello")
	}
	two, three, four, five, six := copied(2, "12"), copied(3, "13"), copied(4, "14"), copied(5, "15"), copied(6, "16")
	whole := [][]byte{two, three, four, five}
	for _, row := range []struct {
		name        string
		n1, n2      [][]byte
		from, first uint64
		unlike      float64
		lead        int
		noResult    bool
	}{
		{"the same copies", whole, whole, 2, 1, 0, 0, false},
		{"one is missing in the middle", [][]byte{two, four, five}, whole, 2, 1, 1, 1, false},
		{"one was skipped", [][]byte{two, fullMessageBytes(3|1<<63, "", "", ""), four, five}, whole, 2, 1, 1, 1, false},
		{"one comes from another message", [][]byte{two, copied(3, "99"), four, five}, whole, 2, 1, 1, 1, false},
		{"one is there that n2 lacks", whole, [][]byte{two, four, five}, 2, 1, 1, 1, false},
		{"n2 got one more meanwhile", whole, append(slices.Clone(whole), six), 2, 1, 0, 0, false},
		{"one differs before the stop", [][]byte{copied(2, "99"), three, four, five}, whole, 3, 1, 0, 0, false},
		{"one was dropped and lies in a file still", [][]byte{three, four, five}, whole, 1, 3, 0, 0, false},
		{"n2 does not come so far", whole, [][]byte{two, three, four}, 2, 1, 0, 1, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := fullRulesRun(t)
			r.ctx, r.lead, r.firsts = t.Context(), 1, map[string]uint64{}
			r.lateFrom, r.heldAt = row.from, jetstream.StreamState{FirstSeq: row.first, LastSeq: 5}
			r.cluster = &plainCluster{roots: []string{t.TempDir(), t.TempDir(), t.TempDir()}}
			for server, messages := range [][][]byte{row.n1, row.n2} {
				dir := r.blocksDir(server, plainMail)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "1.blk"), slices.Concat(messages...), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			r.leadAgain("rules")
			if r.lead != row.lead || (len(r.missing) != 0) != row.noResult {
				t.Errorf("%s: server %d leads, and without a result are %q; want server %d", row.name, r.lead, r.missing, row.lead)
			}
			if !row.noResult && (len(r.checks) != 1 || r.checks[0].Got != row.unlike || r.checks[0].Pass != (row.unlike == 0)) {
				t.Errorf("%s: the checks are %+v, want %g", row.name, r.checks, row.unlike)
			}
		})
	}
}

// TestFullComesTo has a server follow the leader, which stores 100 copies a second, at different distances. One that
// lies a moment behind has caught up, and one that lies further behind, or that stands, has not.
func TestFullComesTo(t *testing.T) {
	for _, row := range []struct {
		name   string
		behind time.Duration
		stands bool
		holds  bool
	}{
		{"at the end", 0, false, true},
		{"a second behind", time.Second, false, true},
		{"six seconds behind", 6 * time.Second, false, false},
		{"one copy behind, and it stands", 10 * time.Millisecond, true, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			leader := func(at time.Duration) uint64 { return uint64((time.Minute + at) / (10 * time.Millisecond)) }
			holds := fullComesTo(t.Context(), leader(0), func() (uint64, error) {
				if row.stands {
					return leader(-row.behind), nil
				}
				return leader(time.Since(began) - row.behind), nil
			})
			if holds != row.holds {
				t.Errorf("%s: it holds the mailbox: %t, want %t", row.name, holds, row.holds)
			}
		})
	}
}

// TestFullLogSays looks only behind the place where the log ended when the server was started again.
func TestFullLogSays(t *testing.T) {
	name := filepath.Join(t.TempDir(), "n1.log")
	const line = "Catchup for stream '$G > PLAIN_MAIL' complete (took 7ms)\n"
	if fullLogSays(name, 0, line) {
		t.Error("a log that is not there says something")
	}
	if err := os.WriteFile(name, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if !fullLogSays(name, 0, line) || fullLogSays(name, int64(len(line)), line) {
		t.Error("the line of an earlier start counts for this one, or its own does not")
	}
}

// TestFullHealthy takes 200 alone for an answer.
func TestFullHealthy(t *testing.T) {
	var status atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/healthz" || request.URL.RawQuery != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	port := server.Listener.Addr().(*net.TCPAddr).Port
	for code, healthy := range map[int64]bool{http.StatusOK: true, http.StatusServiceUnavailable: false} {
		status.Store(code)
		if fullHealthy(t.Context(), port) != healthy {
			t.Errorf("an answer of %d is taken for healthy: %t", code, !healthy)
		}
	}
	server.Close()
	if fullHealthy(t.Context(), port) {
		t.Error("a server that does not answer is healthy")
	}
}

// TestFullApart ends one piece in the middle, as every Fatal does, and goes on behind it.
func TestFullApart(t *testing.T) {
	r := fullRulesRun(t)
	stopped := false
	if r.apart(func() {
		defer func() { stopped = true }()
		runtime.Goexit()
	}) || !stopped {
		t.Errorf("a piece that ended early came to its end, and what it had to stop is stopped: %t", stopped)
	}
	if !r.apart(func() {}) {
		t.Error("a piece that came to its end ended early")
	}
}

// TestFullVoid leaves the part out of the count whose planted fault nobody saw, and no other one.
func TestFullVoid(t *testing.T) {
	r := fullRulesRun(t)
	r.atMost("1", "a", 2, 1, "copies")
	r.atMost("5", "b", 2, 1, "copies")
	r.atMost("5", "c", 0, 1, "copies")
	r.report("7", "d", 9, "s")
	if judged, broken, _ := r.count(); judged != 3 || broken != 2 {
		t.Errorf("%d bounds are judged and %d did not hold, want 3 and 2", judged, broken)
	}
	r.unseen = []string{"condition", "message"}
	if judged, broken, _ := r.count(); judged != 1 || broken != 1 {
		t.Errorf("without part 5 %d bounds are judged and %d did not hold, want 1 and 1", judged, broken)
	}
	if got := strings.Join(r.void(), ","); got != "5" {
		t.Errorf("without a result are the parts %q, want 5", got)
	}
}
