package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// writeBackUnsettledLine is the line an acceptance leaves where its fact did not take and Dispatch
// left the write of its status back unsettled, held whole.
const writeBackUnsettledLine = "api: an acceptance's fact did not take, and Dispatch did not settle the write of its status back, which may have landed; the act's set-back stands for the outbox"

// An unsettled rollback can have landed. A broken fence or a failed read after posting the
// fence must not be reported as Dispatch refusing a write the daemon never sent.
func TestAcceptanceAnswersClaimOnlyWhatTheDaemonKnowsAboutStatusWrites(t *testing.T) {
	failedAfterCommit := &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "the server failed after its commit"}
	starting := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is starting"}
	// heldAcceptance is another status write's row standing at the issue's reading, which the
	// sign-off's request finds there.
	heldAcceptance := record.OwnWriteAsker{Issue: "LEGION-208", ReadingSeq: 7, Status: "backlog", Operation: "legion:outbox:7"}
	for _, tc := range []struct {
		name string
		// run makes the call on a harness of its own, and answers it with the attributes its line
		// names.
		run    func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string)
		status int
		code   string
		says   []string
		// line is the message of the one line the call leaves, holding cause in its error; none
		// where it is empty. notLines are messages the log must not hold.
		line, cause string
		notLines    []string
	}{
		{name: "a sign_off whose fact fails and whose write back a 5xx answers", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, facts, statuses := loggedAcceptanceHarness(t, nil)
			facts.err = errors.New("the apply of the fact failed")
			statuses.writeBackErr = failedAfterCommit
			answer := signOffOf(t, h)
			setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
			return h, answer, map[string]string{"issue": "LEGION-208", "act": "sign_off", "wrote": "retro", "back": "needs_review"}
		}, status: http.StatusInternalServerError, code: "FACT_APPLY_FAILED",
			says: []string{"Dispatch may still show LEGION-208 retro, which the daemon does not record: Dispatch did not settle the write of needs_review back " +
				"(INTERNAL: the server failed after its commit), so it may have landed; the set-back stands, and the outbox writes needs_review back where Dispatch still shows retro"},
			line: writeBackUnsettledLine, cause: "the server failed after its commit",
			notLines: []string{"api: an acceptance's fact did not take, and the status it wrote in Dispatch could not be written back"}},
		{name: "a sign_off whose reading another write holds, and whose fence of it cannot be posted", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, _, statuses := loggedAcceptanceHarness(t, func(fake *statusRecorder) dispatch.Client { return &failedFence{Client: fake, err: starting} })
			standingAsker(t, h, heldAcceptance)
			answer := signOffOf(t, h)
			if len(statuses.acceptanceCalls) != 0 {
				t.Fatalf("Dispatch was sent the acceptance writes %+v, want none", statuses.acceptanceCalls)
			}
			return h, answer, nil
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			says: []string{"another status write holds the reading of LEGION-208 that the retro write of its sign_off is due at, and the daemon could not post the message that fences that write, " +
				"so nothing was written or recorded", "UNAVAILABLE: Dispatch is starting", "retry sign_off"}},
		{name: "a sign_off whose reading another write holds, and whose read after its fence fails", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, _, statuses := loggedAcceptanceHarness(t, nil)
			standingAsker(t, h, heldAcceptance)
			// Every read after the fence is posted fails.
			statuses.beforeRead = func(context.Context, string) {
				if len(statuses.taken) > 0 {
					statuses.readFails = map[string]error{"LEGION-208": starting}
				}
			}
			answer := signOffOf(t, h)
			if want := []string{"PostMessage LEGION-208"}; !slices.Equal(statuses.taken, want) || len(statuses.acceptanceCalls) != 0 {
				t.Fatalf("Dispatch took %q and was sent the acceptance writes %+v, want the held write's fence alone", statuses.taken, statuses.acceptanceCalls)
			}
			return h, answer, nil
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			says: []string{"the Dispatch read of LEGION-208 after another status write held the reading that the retro write of its sign_off was due at failed, " +
				"so nothing was written or recorded", "UNAVAILABLE: Dispatch is starting", "retry sign_off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, recorder, named := tc.run(t)
			answer := refused(t, recorder, tc.status, tc.code)
			if strings.Contains(answer, "refused") {
				t.Fatalf("the answer says %q: it claims a refusal Dispatch did not make", answer)
			}
			for _, want := range tc.says {
				if !strings.Contains(answer, want) {
					t.Errorf("the answer says %q, want it to say %q", answer, want)
				}
			}
			for _, msg := range tc.notLines {
				if lines := statusLines(t, h, msg); len(lines) != 0 {
					t.Errorf("the log holds %d lines %q, want none: %v", len(lines), msg, lines)
				}
			}
			if tc.line == "" {
				return
			}
			line := oneStatusLine(t, h, tc.line)
			wantLineNames(t, line, named)
			if !strings.Contains(line["error"], tc.cause) {
				t.Errorf("the line's error = %q, want it to hold %q: %v", line["error"], tc.cause, line)
			}
		})
	}
}

type failedFence struct {
	dispatch.Client
	err error
}

func (d *failedFence) PostMessage(context.Context, string, string, string) error { return d.err }

// loggedAcceptanceHarness is newAcceptanceHarness, with no judgement, whose server logs to the
// harness's serverLog and takes its Dispatch from over, which is given the harness's fake; a nil
// over serves the fake itself.
func loggedAcceptanceHarness(t *testing.T, over func(*statusRecorder) dispatch.Client) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	var served dispatch.Client = statuses
	if over != nil {
		served = over(statuses)
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: served,
		AcceptanceRetryWait: time.Millisecond, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	return h, facts, statuses
}

// signOffOf is the sign_off of the issue by the architect of its tree.
func signOffOf(t *testing.T, h *harness) *httptest.ResponseRecorder {
	t.Helper()
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	return h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
}
