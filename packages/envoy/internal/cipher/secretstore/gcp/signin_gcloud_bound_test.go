// The bound of the gcloud settings read ends a `gcloud config list` that hangs: the read's
// context, which the bound ends, is the one the gcloud run gets.

package gcp_test

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAHungGcloudSettingsReadIsEndedByItsBound: a `gcloud config list` that never answers is
// ended by the settings read's bound (gcp.Options.GcloudSettingsDeadline, on gcp.Options.Clock),
// which kills it, and never by its own end. The row runs gcloud through a runner that keeps how
// each run ended, moves the fake clock to the bound once the stub's `config list` runs and the
// bound is armed, and requires that `config list` was killed. A read that arms its bound and runs
// gcloud under another context waits for the stub's own end, which exits, and fails the row; the
// clock's armed deadline alone cannot tell that read from one whose bound ended the run.
func TestAHungGcloudSettingsReadIsEndedByItsBound(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudThatAnswers' t.Setenv).
	// settingsDeadline is the bound of the settings read, written here and never read from the code
	// under test.
	const settingsDeadline = time.Second
	const configList = "config list --format=json"
	start := time.Date(2026, time.November, 30, 9, 0, 0, 0, time.UTC)
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcloud := gcptest.UseGcloudThatAnswers(t, &opts, "ada@example.com", "", "hang")
	opts.GcloudSettingsDeadline = settingsDeadline
	clk := clocktest.New(start)
	opts.Clock = clk

	// ended holds, for each gcloud run, its arguments and whether the process exited by itself.
	var mu sync.Mutex
	type run struct {
		args   string
		exited bool
		state  string
	}
	var ended []run
	runner := func(cmd *exec.Cmd) error {
		err := gcptest.Run(cmd)
		r := run{args: strings.Join(cmd.Args[1:], " ")}
		if cmd.ProcessState != nil {
			r.exited, r.state = cmd.ProcessState.Exited(), cmd.ProcessState.String()
		}
		mu.Lock()
		ended = append(ended, r)
		mu.Unlock()
		return err
	}

	var w secretstore.Writer
	var err error
	done := make(chan struct{})
	go func() {
		w, err = gcp.Backend{}.OpenWriter(context.Background(), gcptest.Settings(), secretstore.WriterOptions{Run: runner, Stores: []secretstore.StoreOptions{opts}})
		close(done)
	}()
	// A row that ends before the sign-in returned moves the clock to every bound armed on it, so
	// the sign-in returns before the stub and the settings it reads are taken back.
	t.Cleanup(func() {
		clk.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[len(armed)-1], true
		})
		testwait.Receive(t, "the sign-in to return once its clock passed every bound armed on it", done)
		if w != nil {
			_ = w.Close()
		}
	})

	testwait.Until(t, "the stub's `gcloud config list` to run", func() ([]string, bool) {
		commands := gcloud.Commands(t)
		return commands, slices.Contains(commands, configList)
	})
	testwait.Until(t, "the settings read to arm its bound", func() ([]time.Time, bool) {
		armed := clk.Armed()
		return armed, len(armed) == 1
	})
	clk.Advance(settingsDeadline)
	testwait.Receive(t, "the sign-in whose gcloud settings read hangs to return", done)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, r := range ended {
		if r.args != configList {
			continue
		}
		if r.exited {
			t.Fatalf("`gcloud %s` ended by itself (%s) after the row moved the clock to the read's %s bound; want it killed by that bound (every run: %+v)", configList, r.state, settingsDeadline, ended)
		}
		return
	}
	t.Fatalf("no `gcloud %s` run ended through the writer's runner; runs: %+v", configList, ended)
}
