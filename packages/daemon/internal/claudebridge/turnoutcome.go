package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const reportTimeout = 15 * time.Second

var errReportTimeout = fmt.Errorf("the daemon gave no answer within the report's bound of %s", reportTimeout)

// and decides nothing. No turn the bridge ends ran a prompt of the daemon's — a task reaches
// Claude Code as an inbox delivery, the phase hook's reminder is one, and Claude Code starts a turn
// itself when a background task finishes — so the daemon judges each from its report alone
// (supervise's turnOutcome): every report is marked unprompted and carries the status the
// provider refused the turn with.
type turnReports struct {
	url        string
	bootToken  string
	generation uint64
	client     *http.Client
	clock      Clock
	log        *log.Logger
	sequence   atomic.Uint64
}

func startTurnReports(cfg Config, logger *log.Logger) *turnReports {
	if cfg.DaemonURL == "" || cfg.BootTokenFile == "" || cfg.Generation == 0 {
		logger.Printf("reporting no turn outcomes: this pane names %s", missingReportInputs(cfg))
		return nil
	}
	token, err := os.ReadFile(cfg.BootTokenFile)
	if err != nil {
		logger.Printf("reporting no turn outcomes: the boot token the daemon would recognise this claim by could not be read: %v", err)
		return nil
	}
	return &turnReports{
		url:        strings.TrimSuffix(cfg.DaemonURL, "/") + "/legion/v1/claims/turn-outcome",
		bootToken:  strings.TrimSpace(string(token)),
		generation: cfg.Generation,
		client:     &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, turnTLSTimeouts)},
		clock:      cfg.clock(),
		log:        logger,
	}
}

var turnTLSTimeouts = &tlstimeout.Recorder{Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper}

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

func (r *turnReports) reserve() uint64 {
	if r == nil {
		return 0
	}
	return r.sequence.Add(1)
}

// otherwise, marked unprompted, which is what has the daemon judge it. It reports under sequence
// where the turn reserved one (reserve), else under the next, and returns at once.
func (r *turnReports) turnEnded(sequence uint64, refusal string, status int) {
	if r == nil {
		return
	}
	if sequence == 0 {
		sequence = r.sequence.Add(1)
	}
	request := claim.TurnOutcomeRequest{
		BootToken:  r.bootToken,
		Generation: r.generation,
		Sequence:   sequence,
		Outcome:    claim.TurnClean,
		Unprompted: true,
	}
	if refusal != "" {
		request.Outcome, request.Message = claim.TurnRefused, refusal
		if status >= 100 && status <= 599 {
			request.HTTPStatus = status
		}
	}
	go r.post(request)
}

func (r *turnReports) post(request claim.TurnOutcomeRequest) {
	body, err := json.Marshal(request)
	if err != nil {
		r.log.Printf("could not encode the outcome of turn %d: %v", request.Sequence, err)
		return
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		select {
		case <-r.clock.After(reportTimeout):
			cancel(errReportTimeout)
		case <-ctx.Done():
		}
	}()
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		r.log.Printf("could not report the outcome of turn %d: %v", request.Sequence, redact.RequestError("the daemon", r.url, err))
		return
	}
	post.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(post)
	if err != nil {
		shown := redact.RequestError("the daemon", r.url, err)
		if cause := context.Cause(ctx); cause != nil {
			shown = fmt.Errorf("%w (%v)", cause, shown)
		}
		r.log.Printf("could not report the outcome of turn %d (%s): %v", request.Sequence, request.Outcome, shown)
		return
	}
	defer func() { _ = response.Body.Close() }()
	answer, decoded, retired := decodeTurnOutcome(ctx, response)
	switch {
	case retired:
		return
	case response.StatusCode/100 != 2:
		r.log.Printf("the daemon refused the outcome of turn %d (%s): %s", request.Sequence, request.Outcome, answer)
	case decoded.Failed:
		r.log.Printf("the daemon failed this claim: turn %d ran no prompt of the daemon's and the provider refused it with an error that cannot clear (%s)", request.Sequence, request.Message)
	case decoded.RefusedRun > 0:
		r.log.Printf("reported turn %d as %s; the daemon counts %d refused turns in a row", request.Sequence, request.Outcome, decoded.RefusedRun)
	}
}

func decodeTurnOutcome(ctx context.Context, response *http.Response) (string, claim.TurnOutcomeResponse, bool) {
	var decoded claim.TurnOutcomeResponse
	body, err := readAnswer(response)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = fmt.Errorf("%w (%v)", cause, err)
		}
		return fmt.Sprintf("%s (its answer could not be read: %v)", response.Status, err), decoded, false
	}
	if response.StatusCode == http.StatusConflict {
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &refusal) == nil && refusal.Code == claim.RetiredClaimCode && refusal.Error != "" {
			return "", decoded, true
		}
	}
	if json.Unmarshal(body, &decoded) != nil || len(body) == 0 {
		return fmt.Sprintf("%s %s", response.Status, strings.TrimSpace(string(body))), decoded, false
	}
	return response.Status, decoded, false
}

func readAnswer(response *http.Response) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(http.MaxBytesReader(nil, response.Body, maxAnswerBytes))
	return buffer.Bytes(), err
}

const maxAnswerBytes = 8 << 10
