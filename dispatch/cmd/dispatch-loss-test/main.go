// Command dispatch-loss-test is Dispatch's end of a loss of access, for a test outside Dispatch that joins it to
// the secrets broker: the routes that the broker asks, the writes of package access that take access away, and the
// sender of their notes, each as a deployment runs it, on a database of its own. LOSS_TEST_DATABASE_URL names the
// database of a Dispatch that runs elsewhere and sends its own notes, where the program gives the writes alone.
//
// It takes the flags of a test binary, which bound its waits and its use of the Postgres server. Its one line of
// output is a JSON object with the routes' address, the token of a caller and the address of its calls, or with the
// reason why a test skips. Each call is a POST of its arguments, as a list, to the path of its name. The program
// ends when its input does.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func main() {
	testing.Init()
	flag.Parse()
	os.Exit(storetest.RunProcesses(0, 0, func(int) int { return run(os.Getenv("LOSS_TEST_DATABASE_URL")) }, false))
}

func run(databaseURL string) int {
	p := newProcess()
	var skipped string
	err := p.run(func(t *standIn) {
		defer func() { skipped = t.skipped }()
		d := open(t, databaseURL)
		server := httptest.NewServer(answer(p, d))
		defer server.Close()
		if err := json.NewEncoder(os.Stdout).Encode(map[string]string{"URL": d.URL, "Token": d.Token, "Calls": server.URL}); err != nil {
			t.Fatalf("say that the program is ready: %v", err)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
	})
	if skipped != "" {
		err = json.NewEncoder(os.Stdout).Encode(map[string]string{"Skip": skipped})
	}
	if err = errors.Join(err, p.end()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func open(t testing.TB, databaseURL string) *Dispatch {
	if databaseURL == "" {
		return New(t)
	}
	pool, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(pool.Close)
	return On(pool)
}

func answer(p *process, d *Dispatch) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		call, known := calls[name]
		var args []string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || !known {
			http.Error(w, fmt.Sprintf("no call %s of %v: %v", name, args, err), http.StatusBadRequest)
			return
		}
		var answer any
		if err := p.run(func(t *standIn) { answer = call(t, d, args) }); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}
}

var calls = map[string]func(t testing.TB, d *Dispatch, args []string) any{
	"AddPeople":    func(t testing.TB, d *Dispatch, people []string) any { d.AddPeople(t, people...); return nil },
	"AddProject":   func(t testing.TB, d *Dispatch, a []string) any { d.AddProject(t, a[0], a[1]); return nil },
	"AddPerson":    func(t testing.TB, d *Dispatch, a []string) any { d.AddPerson(t, a[0], a[1]); return nil },
	"RemovePerson": func(t testing.TB, d *Dispatch, a []string) any { return d.RemovePerson(t, a[0], a[1]) },
	"SetOwner":     func(t testing.TB, d *Dispatch, a []string) any { return d.SetOwner(t, a[0], a[1]) },
	"MakePrivate":  func(t testing.TB, d *Dispatch, a []string) any { return d.MakePrivate(t, a[0]) },
	"Limit":        func(t testing.TB, d *Dispatch, a []string) any { return d.Limit(t, a[0]) },
	"SendTo":       func(_ testing.TB, d *Dispatch, a []string) any { d.SendTo(a[0], a[1]); return nil },
	"StopSending":  func(_ testing.TB, d *Dispatch, _ []string) any { d.StopSending(); return nil },
	"AwaitTold":    func(t testing.TB, d *Dispatch, _ []string) any { d.AwaitTold(t); return nil },
	"StopRoutes":   func(_ testing.TB, d *Dispatch, _ []string) any { d.StopRoutes(); return nil },
	"StartRoutes":  func(_ testing.TB, d *Dispatch, _ []string) any { d.StartRoutes(); return nil },
	"SetClock":     func(t testing.TB, d *Dispatch, a []string) any { d.SetClock(t, a[0]); return nil },
	"ServeTokensOf": func(t testing.TB, d *Dispatch, a []string) any {
		d.SetClock(t, a[2])
		return d.ServeTokensOf(t, a[0], a[1])
	},
}
