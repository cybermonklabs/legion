package daemon

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon that mints through its own token manager, as every production daemon does, reads that
// manager's GitHub at the same root as its workflow's reads, and logs a rate reading of each
// installation of each App once its workflow runs: here the implement App lists acme and globex,
// and the review App acme. The reading's own calls go through the process's REST client and count
// as rate_reading. Each App's first mint reads its bot user with the token it minted, a call the
// token manager makes with its own client, and that call counts too, under the caller kind of the
// mint that made it: the reading's own mint, or another loop's when that loop minted first. The
// daemon holds a record on each installation's owner, since a reading names one of the project's
// repositories there, so prepareAtStart, which runs once the API serves, may read a default
// branch of those repositories inside the same window under its own caller kind. So the test
// holds the reading's own count, rate_reading: at least the listing and workflows read, and on
// acme at most the bot-user read beside them, whichever loop minted first.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, in the boot's countingTokens). The boot puts the process's REST client on its counter's transport; the next test of the binary starts from the default.
func TestADaemonBootLogsARateReadingOfEachInstallationWithItsOwnCalls(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	// Each core counter resets an hour ahead: a boot on a loaded machine that outlasted a nearer
	// reset would find the counts of its own calls gone with it, as GitHub's counter is.
	github := rateStandInFor(t, map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}, {id: "79", owner: "globex", repository: "globex/gizmos", coreAhead: time.Hour}},
		"2": {{id: "87", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
	})
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	}
	// The project's live records name a repository on each installation's owner, one of which
	// each read lease names: a daemon of no records reads no installation
	// (rateReadingNoRepository). Each record is held, its task stopped, so no role works it.
	held := func(n, repo string) record.Issue {
		issue := runningRoot(cfg.Project+"-"+n, phase.Held)
		issue.Repo, issue.GitHubRepo = repo, repo
		issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
		return issue
	}
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{held("1", "acme/widgets"), held("2", "globex/gizmos")}})
	var logs testlog.Buffer
	if err := bootsOrExitsOn(t, cfg, nil, github.url, 60*time.Second, slog.New(slog.NewJSONHandler(&logs, nil)), quickAppMints()); err != nil {
		t.Fatalf("boot = %v, want the daemon serving with a token manager of its own", err)
	}

	var lines []rateLine
	testwait.Eventually(t, "a rate reading line for each of the three installations", func() bool {
		lines = rateLines(t, logs.String())
		return len(lines) >= 3
	})
	want := map[string]struct {
		app, owner    string
		installations int
	}{"77": {"1", "acme", 2}, "79": {"1", "globex", 2}, "87": {"2", "acme", 1}}
	for _, line := range lines[:3] {
		installation, listed := want[line.InstallationID]
		if !listed || line.AppID != installation.app || line.Owner != installation.owner || line.Installations != installation.installations ||
			line.Project != cfg.Project || line.Error != "" {
			t.Errorf("the first pass wrote %+v, want one line for each of installations 77 and 79 of App 1 and 87 of App 2, read, of project %s", line, cfg.Project)
			continue
		}
		delete(want, line.InstallationID)
		maxReading := map[string]int{"77": 3, "79": 2, "87": 3}[line.InstallationID]
		if reading := line.CoreOwn["rate_reading"]; reading < 2 || reading > maxReading {
			t.Errorf("installation %s's core_own = %v, want rate_reading between 2 and %d: the reading's listing and workflows read, and on acme its App's bot-user read when the reading minted first", line.InstallationID, line.CoreOwn, maxReading)
		}
	}
	if len(want) != 0 {
		t.Errorf("the first pass wrote no line for installations %v:\n%s", want, logs.String())
	}
}

// A workflow that fails after taking the process's transport releases it, so a later boot or
// another test never inherits the failed workflow's counter. The initial nondefault transport is
// the control: a refusal before workflow construction cannot satisfy this check accidentally.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport).
func TestARefusedWorkflowBootReleasesItsRateTransport(t *testing.T) {
	counter := githubrate.NewCounter()
	githubrest.SetTransport(counter.Transport(nil))
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	if githubrest.HTTPClient() == http.DefaultClient {
		t.Fatal("the control did not install a nondefault transport")
	}
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: "not a private key"},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: "not a private key"},
	}
	if err := bootsOrExitsOn(t, cfg, nil, "http://github.invalid", 60*time.Second, quietLogger(), quickAppMints()); err == nil {
		t.Fatal("the invalid App key did not refuse workflow boot")
	}
	if githubrest.HTTPClient() != http.DefaultClient {
		t.Error("the refused workflow left its counting transport installed")
	}
}

// A normal workflow stop releases only the transport it owns. A supplied token source owns no
// counter, so stopping that workflow cannot reset a transport installed by another caller.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport).
func TestWorkflowStopReleasesOnlyItsOwnedRateTransport(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	for _, owns := range []bool{false, true} {
		githubrest.SetTransport(githubrate.NewCounter().Transport(nil))
		workflow := &workflowRuntime{ownsTransport: owns}
		if owns {
			workflow.receipts = githubrate.NewReceiptStream(githubrate.ProcessIdentity{
				Program: "daemon", Process: "fixture", Revision: "fixture-revision",
			}, quietLogger(), time.Now)
		}
		workflow.stop()
		if reset := githubrest.HTTPClient() == http.DefaultClient; reset != owns {
			t.Errorf("stop with owned counter %t reset the transport: %t", owns, reset)
		}
	}
}
