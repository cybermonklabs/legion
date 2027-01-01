package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// An operator can tell one outage of the broker's own sources from another by its log. Each outage
// gives the refused admission an ERROR line of its own that names its cause, and a roster that lost
// its reads to it writes one WARN or ERROR line that names the cause too. With no outage, neither
// writes one, and the roster has its rows.
func TestOrdinaryGradeEachOutageHasALogLineOfItsOwn(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	seen := 0
	problems := func() []string {
		var lines []string
		records := capture.Records()
		for _, record := range records[seen:] {
			if record.Level < slog.LevelWarn {
				continue
			}
			line := record.Level.String() + " " + record.Message
			record.Attrs(func(a slog.Attr) bool {
				line += fmt.Sprintf(" %s=%v", a.Key, a.Value)
				return true
			})
			lines = append(lines, line)
		}
		seen = len(records)
		return lines
	}
	// cause is what each outage's own source gives, which its admission's line and its roster's line
	// must carry: the class of the secret store's failure, never its text (the fixture's error begins
	// "fixture:"), the App secret's fault, the mint's status of GitHub's refusal, the mint's class of a
	// transport failure, and GitHub's status on a read.
	cause := map[outageKind]string{
		outageSecretStore:    "describe the App secret: the store failed; its message is not printed",
		outageUnusableSecret: "it carries a tier tag",
		outageAppKey:         "HTTP 401",
		outageNetwork:        "gave no usable HTTP answer",
		outageGitHub:         "answered 502",
	}
	admissionLines := map[string]outageKind{}
	for _, outage := range []outageKind{"", outageSecretStore, outageUnusableSecret, outageAppKey, outageNetwork, outageGitHub} {
		t.Run("outage: "+string(outage), func(t *testing.T) {
			b := newAdmissionBudgetBroker(t)
			if status, code := b.admit(t, 1); status != http.StatusOK {
				t.Fatalf("admission before the outage = %d %q, want 200", status, code)
			}
			if lines := problems(); len(lines) != 0 {
				t.Fatalf("admission before the outage logged %q, want no problem", lines)
			}
			b.outage.Store(outage)
			status, code := b.admit(t, 2)
			admission := problems()
			roster, err := b.grades.Reads.Installs(t.Context())
			rosterLines := problems()
			t.Logf("admission %d %q logged %q; roster of %d rows, evidence unavailable %v, error %v, logged %q",
				status, code, admission, len(roster.Rows), roster.PendingEvidenceUnavailable, err, rosterLines)
			if outage == "" {
				if status != http.StatusOK || len(admission) != 0 || err != nil || len(roster.Rows) != 2 || len(rosterLines) != 0 {
					t.Errorf("with no outage: want 200, both rows and no problem logged")
				}
				return
			}
			if status != http.StatusServiceUnavailable || len(admission) != 1 {
				t.Fatalf("want 503 and one line")
			}
			if other, taken := admissionLines[admission[0]]; taken {
				t.Errorf("the admission's line is the same as when %s: %s", other, admission[0])
			}
			admissionLines[admission[0]] = outage
			if !strings.Contains(admission[0], cause[outage]) {
				t.Errorf("the admission's line does not name the cause %q: %s", cause[outage], admission[0])
			}
			if err != nil || len(roster.Rows) != 0 || !roster.PendingEvidenceUnavailable {
				t.Errorf("want a roster of no rows that says evidence is unavailable")
			}
			if len(rosterLines) != 1 {
				t.Fatalf("the roster lost its reads and logged %d problem lines, want one", len(rosterLines))
			}
			if !strings.Contains(rosterLines[0], cause[outage]) {
				t.Errorf("the roster's line does not name the cause %q: %s", cause[outage], rosterLines[0])
			}
			if outage == outageSecretStore && strings.Contains(admission[0]+rosterLines[0], "fixture:") {
				t.Errorf("a line carries the secret store's own text: %s / %s", admission[0], rosterLines[0])
			}
		})
	}
}

// outageAWSAnswer is AWS Secrets Manager refusing the broker with a message that carries a body, a
// signed query and a token, which the broker's AWS store passes on as AWS sends it.
const outageAWSAnswer outageKind = "AWS returns an error with an upstream message"
const outageAWSMessage = "synthetic-response-body https://fixture.invalid/result?sig=synthetic-signature synthetic-token"

// The admission's 503 line and the roster's line name AWS's refusal by its error code and HTTP
// status, the class of the secret store's failure, and carry none of AWS's message.
func TestOrdinaryGradeAWSSecretStoreAnswerIsNotLogged(t *testing.T) {
	// Not parallel: it captures the process's default logger (logtest.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	b := newAdmissionBudgetBroker(t)
	if status, code := b.admit(t, 1); status != http.StatusOK {
		t.Fatalf("setup admission = %d %q, want 200", status, code)
	}
	b.outage.Store(outageAWSAnswer)
	if status, code := b.admit(t, 2); status != http.StatusServiceUnavailable || code != "install_unverified" {
		t.Fatalf("failed admission = %d %q, want 503 install_unverified", status, code)
	}
	if roster, err := b.grades.Reads.Installs(t.Context()); err != nil || !roster.PendingEvidenceUnavailable || len(roster.Rows) != 0 {
		t.Fatalf("unexpected failed-read roster: %+v, %v", roster, err)
	}
	var problems int
	for _, record := range capture.Records() {
		if record.Level < slog.LevelWarn {
			continue
		}
		problems++
		record.Attrs(func(a slog.Attr) bool {
			if a.Key != "error" {
				return true
			}
			cause := fmt.Sprint(a.Value)
			if !strings.Contains(cause, "describe the App secret: the store refused it: AccessDeniedException (HTTP 400)") {
				t.Errorf("%s did not diagnose the AWS refusal by its class: %s", record.Message, cause)
			}
			for _, marker := range []string{"synthetic-response-body", "sig=synthetic-signature", "synthetic-token"} {
				if strings.Contains(cause, marker) {
					t.Errorf("%s copied upstream marker %q into its error cause", record.Message, marker)
				}
			}
			return true
		})
	}
	if problems != 2 {
		t.Fatalf("got %d problem logs, want one each for the admission and the roster", problems)
	}
}

// outageGoogleAnswer is Google Secret Manager refusing the broker's store with a status message that
// carries a body, a signed query and a token (admissionBudgetBroker.google).
const outageGoogleAnswer outageKind = "Google returns an error with an upstream message"

// On Google, where the broker runs, the admission's 503 line and the roster's line name the store's
// answer by its gRPC code, so that an operator can tell a missing grant from an outage of Google,
// and carry none of the status message.
func TestOrdinaryGradeGoogleSecretStoreAnswerNamesItsCodeOnly(t *testing.T) {
	for _, code := range []codes.Code{codes.PermissionDenied, codes.Internal} {
		t.Run(code.String(), func(t *testing.T) {
			// Not parallel: it captures the process's default logger (logtest.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			b := newAdmissionBudgetBroker(t)
			if status, got := b.admit(t, 1); status != http.StatusOK {
				t.Fatalf("setup admission = %d %q, want 200", status, got)
			}
			fake := gcptest.NewFakeSecretManager()
			fake.RefuseMethods = map[string]codes.Code{"GetSecret": code}
			fake.RefuseText = " " + outageAWSMessage
			b.google = gcp.New(gcptest.Start(t, fake), "projects/example-project/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets")
			b.outage.Store(outageGoogleAnswer)
			if status, got := b.admit(t, 2); status != http.StatusServiceUnavailable || got != "install_unverified" {
				t.Fatalf("failed admission = %d %q, want 503 install_unverified", status, got)
			}
			if roster, err := b.grades.Reads.Installs(t.Context()); err != nil || !roster.PendingEvidenceUnavailable || len(roster.Rows) != 0 {
				t.Fatalf("unexpected failed-read roster: %+v, %v", roster, err)
			}
			var problems int
			for _, record := range capture.Records() {
				if record.Level < slog.LevelWarn {
					continue
				}
				problems++
				record.Attrs(func(a slog.Attr) bool {
					if a.Key != "error" {
						return true
					}
					cause := fmt.Sprint(a.Value)
					if want := "describe the App secret: the store answered gRPC code " + code.String(); !strings.Contains(cause, want) {
						t.Errorf("%s did not name Google's answer by its code (%q): %s", record.Message, want, cause)
					}
					for _, marker := range []string{"synthetic-response-body", "sig=synthetic-signature", "synthetic-token", "the fake refuses"} {
						if strings.Contains(cause, marker) {
							t.Errorf("%s copied upstream marker %q into its error cause", record.Message, marker)
						}
					}
					return true
				})
			}
			if problems != 2 {
				t.Fatalf("got %d problem logs, want one each for the admission and the roster", problems)
			}
		})
	}
}
