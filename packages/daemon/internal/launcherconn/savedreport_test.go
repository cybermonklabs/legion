package launcherconn

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type savedReportRuns struct {
	AgentRuns
	send func(token claim.Token, file string) (int, string, error)
}

func (r savedReportRuns) SendReport(_ context.Context, token claim.Token, file json.RawMessage) (int, string, error) {
	return r.send(token, string(file))
}

func serveSavedReports(t *testing.T, runs AgentRuns) *launcherPeer {
	t.Helper()
	launchers := testLaunchers()
	launchers.AgentRuns = runs
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	return &launcherPeer{write: shimwire.NewWriter(peer), read: shimwire.NewReader(peer)}
}

func (p *launcherPeer) savedReport(t *testing.T, ask shimwire.LauncherSavedReport) shimwire.LauncherSavedReportAnswer {
	t.Helper()
	if err := p.write.WriteFrame(ask); err != nil {
		t.Fatalf("the connection did not take a saved report: %v", err)
	}
	return answerOf[shimwire.LauncherSavedReportAnswer](t, p)
}

func TestASavedReportGetsItsAnswerUnderItsID(t *testing.T) {
	t.Parallel()
	const file = `{"kind":"report","body":"<b>"}`
	receipt := "{\"id\": \"r1\"}\n"
	peer := serveSavedReports(t, savedReportRuns{send: func(token claim.Token, got string) (int, string, error) {
		if token != workerToken || got != file {
			return 0, "", errors.New("the daemon got the report " + got + " of " + string(token))
		}
		return 200, receipt, nil
	}})
	answer := peer.savedReport(t, shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage(file)})
	if want := (shimwire.LauncherSavedReportAnswer{ID: "report-1", Status: 200, Body: receipt}); answer != want {
		t.Fatalf("the answer is %+v, want %+v", answer, want)
	}
}

func TestASavedReportWithoutAFinalAnswerSaysWhy(t *testing.T) {
	t.Parallel()
	away := savedReportRuns{send: func(claim.Token, string) (int, string, error) { return 0, "", errors.New("Dispatch is away") }}
	whole := shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage("{}")}
	for name, tc := range map[string]struct {
		runs AgentRuns
		ask  shimwire.LauncherSavedReport
		says string
	}{
		"the daemon has none":           {away, whole, "Dispatch is away"},
		"the line lacks its generation": {away, shimwire.LauncherSavedReport{ID: "report-1", Request: json.RawMessage("{}")}, "generation"},
		"the daemon sends no reports":   {nil, whole, errReportsNotSent.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			peer := serveSavedReports(t, tc.runs)
			for range 2 {
				answer := peer.savedReport(t, tc.ask)
				if answer.ID != "report-1" || answer.Status != 0 || answer.Body != "" || !strings.Contains(answer.Error, tc.says) {
					t.Fatalf("the answer is %+v, want an error that says %q and nothing that looks final", answer, tc.says)
				}
			}
		})
	}
}

func TestAReceiptThatFitsNoLineComesWithoutTheReport(t *testing.T) {
	t.Parallel()
	receipt := report.Receipt{ID: "r1", Issue: "LEGION-209", Run: "a1", Launch: 3, Session: "ses-1", Status: "historical", Reason: "retired",
		Facts: report.Facts{Summary: "Done.", Body: strings.Repeat("<", shimwire.MaxFrameBytes/7)}}
	whole, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	peer := serveSavedReports(t, savedReportRuns{send: func(claim.Token, string) (int, string, error) { return 200, string(whole), nil }})
	for range 2 {
		answer := peer.savedReport(t, shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage("{}")})
		var got report.Receipt
		if err := json.Unmarshal([]byte(answer.Body), &got); err != nil || answer.Status != 200 || answer.Error != "" {
			t.Fatalf("the answer has the status %d, the error %q and the body %.80q (%v), want the receipt", answer.Status, answer.Error, answer.Body, err)
		}
		want := receipt
		want.Facts = report.Facts{}
		if got.ID != want.ID || got.Launch != want.Launch || got.Status != want.Status || got.Reason != want.Reason || got.Body != "" {
			t.Fatalf("the receipt is %+v, want %+v", got, want)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(answer.Body), &fields); err != nil {
			t.Fatal(err)
		}
		if _, summary := fields["summary"]; summary {
			t.Errorf("the answer %s has an empty summary, and the agent reads that Dispatch took a report without one", answer.Body)
		}
		if where, _ := fields["facts_left_out"].(string); !strings.Contains(where, "/api/v2/issues/LEGION-209/runs/a1/reports/r1") {
			t.Errorf("the answer %s does not say where the facts of the report are", answer.Body)
		}
	}
}
