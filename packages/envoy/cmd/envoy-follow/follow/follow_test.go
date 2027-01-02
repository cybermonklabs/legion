package follow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	_ "unsafe"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/program"
)

//go:linkname buildCommit github.com/sjawhar/envoy/internal/buildversion.commit
var buildCommit string

// Not parallel: it sets the commit of the whole process.
func TestPresence_NamesTheCommitThatTheConnectionNames(t *testing.T) {
	was := buildCommit
	defer func() { buildCommit = was }()
	buildCommit = strings.Repeat("c", 40)
	if got, want := presence().PluginVersion, "legion@"+buildCommit; got != want {
		t.Errorf("the command names the build %q to Envoy, and %q on its connection", got, want)
	}
	buildCommit = ""
	if presence().PluginVersion == "" {
		t.Error("a build without a commit names no build to Envoy")
	}
}

// refusesEach is a server that names the servers others to whoever connects, and lets nobody in. What a program shows
// it comes on the channel.
func refusesEach(t *testing.T, others ...string) (address string, shown chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	info, err := json.Marshal(map[string]any{"server_id": "example", "version": "2.15.4", "proto": 1, "headers": true, "max_payload": 1 << 20, "connect_urls": others})
	if err != nil {
		t.Fatal(err)
	}
	shown = make(chan string, 10)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			fmt.Fprintf(conn, "INFO %s\r\n", info)
			line, _ := bufio.NewReader(conn).ReadString('\n')
			shown <- line
			fmt.Fprint(conn, "-ERR 'Authorization Violation'\r\n")
			_ = conn.Close()
		}
	}()
	return listener.Addr().String(), shown
}

func TestDial_ShowsTheProgramsOwnTokenToTheServersThatItNamesAlone(t *testing.T) {
	t.Parallel()
	const own = "program_a_b_c"
	for name, row := range map[string]struct {
		program string
		want    int
		says    string
	}{
		"its own token":              {own, 1, "authorization"},
		"a token of another account": {"program_d_e_f", 0, "another program than " + own},
	} {
		unnamed, leaked := refusesEach(t)
		named, shown := refusesEach(t, unnamed)
		f := &follower{program: own, Settings: Settings{
			Servers: []string{"nats://" + named}, Out: io.Discard, Clock: clock.Real(),
			SignIn: func(context.Context) (SignedIn, error) {
				return SignedIn{Program: row.program, Account: "an account", Options: []nats.Option{nats.Token("a-token")}}, nil
			},
		}}
		f.dials = nativeclient.NATS(nativeclient.NATSConfig{Servers: f.Servers, Session: own, Name: command, NoRoles: true})
		rights, err := nativeclient.NewRights(own, program.Rights(own))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.dial(t.Context(), rights, nativeclient.Events{}); err == nil || !strings.Contains(strings.ToLower(err.Error()), row.says) {
			t.Errorf("%s: the dial ends with %v, want %q", name, err, row.says)
		}
		if len(shown) != row.want || row.want > 0 && !strings.Contains(<-shown, "a-token") {
			t.Errorf("%s: the named server sees %d connections, want %d with the token", name, len(shown), row.want)
		}
		if len(leaked) != 0 {
			t.Errorf("%s: a server that only the other server names is shown %q", name, <-leaked)
		}
	}
}

func TestSaysTrouble_TheSameOnceInTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		f := &follower{Settings: Settings{Out: &out, Clock: clock.Real()}}
		for _, step := range []struct {
			after time.Duration
			line  string
			want  int
		}{{0, "no server", 1}, {10*time.Minute - 1, "no server", 1}, {1, "no server", 2}, {0, "no token", 3}} {
			time.Sleep(step.after)
			f.saysTrouble(step.line)
			if got := strings.Count(out.String(), "\n"); got != step.want {
				t.Errorf("%v later, with %q, the command has said %d lines, want %d", step.after, step.line, got, step.want)
			}
		}
	})
}
