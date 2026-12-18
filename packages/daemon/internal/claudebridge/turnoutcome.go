package claudebridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemonwait"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/timewords"
)

const (
	firstPause   = 500 * time.Millisecond
	longestPause = 30 * time.Second
)

var (
	errReportTimeout  = fmt.Errorf("the daemon gave no answer within the report's bound of %s", timewords.Words(daemonwait.RestartBudget))
	errAttemptTimeout = fmt.Errorf("the daemon gave no answer within %s", timewords.Words(daemonwait.AttemptLimit))
	waitProducerID    = rand.Text()
	waitSequence      atomic.Uint64
)

// turnReports is the bridge as the Claude Code backend's producer of turn outcomes: every turn the
// bridge ends is reported to the daemon, clean or refused, with the bridge's own sequence within
// its launch generation (POST /legion/v1/claims/turn-outcome). The daemon derives the claim's run
// of refused turns from those reports and answers each report with it; the run fails no claim
// and decides nothing. A turn that ran no prompt of the daemon's — one an
// inbox delivery started, the phase hook's reminder among them, or one Claude Code started itself
// when a background task finished — is judged by the daemon from its report alone, since no
// prompt result comes for it (supervise's turnOutcome), so its report says so and carries the
// status the provider refused it with.
//
// The bridge is the producer because it is what sees the refusal: a step Claude Code ends with an
// error is the assistant message it writes with stopReason "error" (result), and the pane's own
// Claude Code hook for a stopped turn is not measured to fire in a pod
// (packages/claude-envoy/src/legion-phase-hook.ts). The bridge holds no registration secret — the
// claim's registration is claude-envoy's, inside Claude Code — so it names itself with the
// launch's boot token, the file its pane is told, which the daemon resolves to this claim.
//
// Each report is made from a goroutine of its own and nothing waits for it: the bridge's loop must
// stay answerable to the shim, to Claude Code and to its own end at every moment. A report the
// bridge's exit cuts short is a turn the daemon never hears of, which counts neither way, and the
// bridge is torn down only when its pane is ending.
type turnReports struct {
	ctx        context.Context
	pending    sync.WaitGroup
	claimToken claim.Token
	sessionID  string
	url        string
	bootToken  string
	generation uint64
	client     *http.Client
	// clock is the bridge's (Config.Clock), which the report's bound runs on.
	clock Clock
	log   *log.Logger
	// sequence is the bridge's own count of the report numbers it has taken at generation, from 1.
	// The numbers order the reports by when the provider answered each turn's newest step, which
	// is the order the daemon judges them in (supervise's compareTurnOutcomes): a turn's number is
	// taken when it ends, unless another turn's result is reported while it already holds a result
	// of its own, which reserves it first (reserve). A reserved number a newer result of the turn
	// leaves unused is skipped. It is atomic because the posts run off the loop, though only the
	// loop ever takes a number.
	sequence atomic.Uint64
}

// startTurnReports is the reporter for cfg, or nil when the environment the bridge was given names
// no daemon, no boot token file or no generation: a bridge run by hand reports to nobody. A boot
// token file it cannot read is the same, said once, since nothing it could report would
// authenticate.
func startTurnReports(ctx context.Context, cfg Config, logger *log.Logger) *turnReports {
	if cfg.DaemonURL == "" || cfg.BootTokenFile == "" || cfg.Generation == 0 {
		logger.Printf("reporting no turn outcomes: this pane names %s", missingReportInputs(cfg))
		return nil
	}
	token, err := os.ReadFile(cfg.BootTokenFile)
	if err != nil {
		logger.Printf("reporting no turn outcomes: the boot token the daemon would recognise this claim by could not be read: %v", err)
		return nil
	}
	// The report sends over http.DefaultTransport with a record of each TLS handshake timeout it
	// meets (turnTLSTimeouts), which hands the report the transport's own error.
	return &turnReports{
		ctx:        ctx,
		claimToken: cfg.ClaimToken,
		sessionID:  cfg.SessionID,
		url:        strings.TrimSuffix(cfg.DaemonURL, "/") + "/legion/v1/claims/turn-outcome",
		bootToken:  strings.TrimSpace(string(token)),
		generation: cfg.Generation,
		client:     &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, turnTLSTimeouts)},
		clock:      cfg.clock(),
		log:        logger,
	}
}

// turnTLSTimeouts is the record the bridge writes to its standard error when a report's call
// meets `net/http: TLS handshake timeout` (tlstimeout.Recorder.Record), as legion: the host, the
// phases of a fresh Go handshake and a curl handshake to it, this process's CPU and the cgroup's,
// at most once a minute. Its curl starts through procgroup.NoReaper: the bridge reaps no child it
// did not start. A test replaces it.
var turnTLSTimeouts = &tlstimeout.Recorder{Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper}

// missingReportInputs names what a pane that reports nothing is missing, so the one log line says
// which value to look for rather than that something is absent.
func missingReportInputs(cfg Config) string {
	var missing []string
	if cfg.DaemonURL == "" {
		missing = append(missing, "no LEGION_DAEMON_URL")
	}
	if cfg.BootTokenFile == "" {
		missing = append(missing, "no LEGION_BOOT_TOKEN_FILE")
	}
	if cfg.Generation == 0 {
		missing = append(missing, "no LEGION_GENERATION")
	}
	return strings.Join(missing, ", ")
}

// reserve takes the next sequence for a turn whose report comes later, and 0 for a pane that
// reports to nobody.
func (r *turnReports) reserve() uint64 {
	if r == nil {
		return 0
	}
	return r.sequence.Add(1)
}

// turnEnded reports the turn the bridge has just ended: refused, with what the provider said and
// the HTTP status it answered (0 where Claude Code named none), when a step of it failed, and clean
// otherwise. prompted is whether the turn ran the daemon's prompt, whose prompt_result then judges
// it: the report of a turn that ran none is marked unprompted, which is what has the daemon judge
// it. It reports under sequence where the turn reserved one (reserve), else under the next, and
// returns at once with the sequence it used, 0 for a pane that reports to nobody.
func (r *turnReports) turnEnded(sequence uint64, refusal string, status int, prompted bool) uint64 {
	if r == nil {
		return 0
	}
	if sequence == 0 {
		sequence = r.sequence.Add(1)
	}
	request := claim.TurnOutcomeRequest{
		BootToken:  r.bootToken,
		Generation: r.generation,
		Sequence:   sequence,
		Outcome:    claim.TurnClean,
		Unprompted: !prompted,
	}
	if refusal != "" {
		request.Outcome, request.Message = claim.TurnRefused, refusal
		// A number outside the HTTP range is no status the provider answered, and the daemon
		// takes such a number as no status, with a warning that names it, so the bridge sends the
		// refusal as one whose status cannot be read and leaves the daemon nothing to warn about.
		if status >= 100 && status <= 599 {
			request.HTTPStatus = status
		}
	}
	sessionID := r.sessionID
	r.pending.Add(1)
	go func() {
		defer r.pending.Done()
		r.post(request, sessionID)
	}()
	return sequence
}

func (r *turnReports) stop() {
	if r != nil {
		r.pending.Wait()
	}
}

// post makes one report and logs what the daemon made of it. A retired-claim refusal is a
// normal end of the claim; every other refusal is logged.
func (r *turnReports) post(request claim.TurnOutcomeRequest, sessionID string) {
	body, err := json.Marshal(request)
	if err != nil {
		r.log.Printf("could not encode the outcome of turn %d: %v", request.Sequence, err)
		return
	}
	wait := turnReportWait{
		started: r.clock.Now(),
		record: daemonWaitRecord{
			Event: "daemon_wait", Version: 1, Producer: "go-turn-report", ProducerID: waitProducerID,
			ClaimToken: string(r.claimToken), SessionID: sessionID, Generation: request.Generation,
			Operation: "claims/turn-outcome",
		},
	}
	outcome := "failed"
	defer func() {
		if wait.record.WaitID == "" {
			return
		}
		now := r.clock.Now()
		wait.record.Phase, wait.record.Outcome = "end", outcome
		wait.record.AtMS = now.UnixMilli()
		wait.record.ElapsedDaemonWaitMS = max(0, now.Sub(wait.started).Milliseconds())
		r.writeWaitRecord(wait.record)
	}()
	answer, err := r.deliver(r.ctx, request, body, &wait)
	if err != nil {
		switch {
		case errors.Is(err, errReportTimeout):
			outcome = "expired"
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			outcome = "cancelled"
		}
		if wait.attempted && (outcome == "expired" || outcome == "cancelled") {
			r.beginWait(&wait)
		}
		r.log.Printf("could not report the outcome of turn %d (%s): %v", request.Sequence, request.Outcome, redact.RequestError("the daemon", r.url, err))
		return
	}
	var decoded claim.TurnOutcomeResponse
	switch {
	case answer.code == http.StatusConflict && retiredClaimRefusal(answer.body):
		// The daemon answered: the claim retired, which ends its reports and is logged by nobody.
		outcome = "refused"
	case answer.code/100 != 2:
		outcome = "refused"
		r.log.Printf("the daemon refused the outcome of turn %d (%s): HTTP %d", request.Sequence, request.Outcome, answer.code)
	case json.Unmarshal(answer.body, &decoded) != nil || len(answer.body) == 0:
		r.log.Printf("could not read the daemon's answer to the outcome of turn %d: invalid turn outcome response", request.Sequence)
	case decoded.Failed:
		outcome = "success"
		r.log.Printf("the daemon failed this claim: turn %d ran no prompt of the daemon's and the provider refused it with an error that cannot clear", request.Sequence)
	case decoded.RefusedRun > 0:
		outcome = "success"
		r.log.Printf("reported turn %d as %s; the daemon counts %d refused turns in a row", request.Sequence, request.Outcome, decoded.RefusedRun)
	default:
		outcome = "success"
	}
}

type daemonAnswer struct {
	code int
	body []byte
}

type daemonWaitRecord struct {
	Event               string `json:"event"`
	Version             int    `json:"version"`
	Producer            string `json:"producer"`
	ProducerID          string `json:"producerId"`
	WaitID              string `json:"waitId"`
	ClaimToken          string `json:"claimToken"`
	SessionID           string `json:"sessionId"`
	Generation          uint64 `json:"generation"`
	Operation           string `json:"operation"`
	Phase               string `json:"phase"`
	AtMS                int64  `json:"atMs"`
	ElapsedDaemonWaitMS int64  `json:"elapsedDaemonWaitMs"`
	Outcome             string `json:"outcome"`
}

type turnReportWait struct {
	started   time.Time
	attempted bool
	observed  bool
	record    daemonWaitRecord
}

func (r *turnReports) beginWait(wait *turnReportWait) {
	if wait.observed {
		return
	}
	wait.observed = true
	if !waitIdentityPart(wait.record.ClaimToken) || !waitIdentityPart(wait.record.SessionID) || wait.record.Generation == 0 {
		r.log.Print("daemon wait observation unavailable: missing or invalid launch identity")
		return
	}
	wait.record.WaitID = strconv.FormatUint(waitSequence.Add(1), 10)
	wait.record.Phase, wait.record.Outcome = "start", "waiting"
	wait.record.AtMS = wait.started.UnixMilli()
	r.writeWaitRecord(wait.record)
}

func waitIdentityPart(value string) bool {
	if len(value) == 0 || len(value) > 512 {
		return false
	}
	for _, ch := range value {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '.' || ch == '-' {
			continue
		}
		return false
	}
	return true
}

func (r *turnReports) writeWaitRecord(record daemonWaitRecord) {
	encoded, _ := json.Marshal(record)
	r.log.Print(string(encoded))
}

func (r *turnReports) deliver(ctx context.Context, request claim.TurnOutcomeRequest, body []byte, wait *turnReportWait) (daemonAnswer, error) {
	// Only this channel ages the report, including every attempt's body and every retry pause.
	bound := r.clock.After(daemonwait.RestartBudget)
	pause := firstPause
	for waiting := false; ; waiting = true {
		select {
		case <-ctx.Done():
			return daemonAnswer{}, ctx.Err()
		case <-bound:
			return daemonAnswer{}, errReportTimeout
		default:
		}
		wait.attempted = true
		answer, err := r.attempt(ctx, body, bound)
		if !notServing(answer, err) {
			return answer, err
		}
		r.beginWait(wait)
		if !waiting {
			r.log.Printf("the Legion daemon is unreachable, most likely restarting; the outcome of turn %d (%s) is being sent again for up to %s",
				request.Sequence, request.Outcome, timewords.Words(daemonwait.RestartBudget))
		}
		select {
		case <-ctx.Done():
			return daemonAnswer{}, ctx.Err()
		case <-bound:
			return daemonAnswer{}, errReportTimeout
		case <-r.clock.After(pause):
		}
		pause = min(2*pause, longestPause)
	}
}

func (r *turnReports) attempt(parent context.Context, body []byte, bound <-chan time.Time) (daemonAnswer, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return daemonAnswer{}, err
	}
	post.Header.Set("Content-Type", "application/json")
	attemptBound := r.clock.After(daemonwait.AttemptLimit)
	var answer daemonAnswer
	var failure error
	done := make(chan struct{})
	go func() {
		defer close(done)
		if failure = ctx.Err(); failure != nil {
			return
		}
		response, err := r.client.Do(post)
		if err != nil {
			failure = err
			return
		}
		defer func() { _ = response.Body.Close() }()
		answer.code = response.StatusCode
		answer.body, failure = readAnswer(response)
	}()
	select {
	case <-parent.Done():
		err = parent.Err()
	case <-bound:
		err = errReportTimeout
	case <-attemptBound:
		err = errAttemptTimeout
	case <-done:
		return answer, failure
	}
	// A cancelled attempt must finish before its replacement, or bridge shutdown, can finish.
	cancel()
	<-done
	return daemonAnswer{}, err
}

func notServing(answer daemonAnswer, err error) bool {
	if err != nil {
		if errors.Is(err, errAttemptTimeout) {
			return true
		}
		if errors.Is(err, context.Canceled) {
			return false
		}
		var unresolved *net.DNSError
		var timeout interface{ Timeout() bool }
		for _, end := range []error{syscall.ECONNREFUSED, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
			syscall.ECONNRESET, syscall.EPIPE, syscall.ETIMEDOUT, io.EOF, io.ErrUnexpectedEOF} {
			if errors.Is(err, end) {
				return true
			}
		}
		return errors.As(err, &unresolved) || errors.As(err, &timeout) && timeout.Timeout()
	}
	if !httpoutage.Is(answer.code) {
		return false
	}
	var refusal map[string]json.RawMessage
	if json.Unmarshal(answer.body, &refusal) != nil {
		return true
	}
	var message string
	if json.Unmarshal(refusal["error"], &message) != nil || message == "" {
		return true
	}
	var code string
	if value, present := refusal["code"]; present {
		// Invalid optional codes invalidate the refusal, just as LegionErrorResponse does.
		return json.Unmarshal(value, &code) != nil || code == ""
	}
	return answer.code == http.StatusBadGateway || answer.code == http.StatusServiceUnavailable || answer.code == http.StatusGatewayTimeout
}

// retiredClaimRefusal is whether a 409 answer's body is the daemon's retired-claim refusal: its
// code and a sentence. A retired claim's report is a normal end of the claim, not a refusal to log.
func retiredClaimRefusal(body []byte) bool {
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &refusal) == nil && refusal.Code == claim.RetiredClaimCode && refusal.Error != ""
}

// readAnswer reads at most maxAnswerBytes of the daemon's answer: a refusal is a sentence, and
// nothing the bridge logs needs more.
func readAnswer(response *http.Response) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(http.MaxBytesReader(nil, response.Body, maxAnswerBytes))
	return buffer.Bytes(), err
}

// maxAnswerBytes bounds what the bridge reads of the daemon's answer.
const maxAnswerBytes = 8 << 10
