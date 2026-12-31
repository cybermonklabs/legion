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
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const reportTimeout = 15 * time.Second

var errReportTimeout = fmt.Errorf("the daemon gave no answer within the report's bound of %s", reportTimeout)

type turnReports struct {
	daemonURL  string
	url        string
	bootToken  string
	generation uint64
	client     *http.Client
	clock      Clock
	log        *log.Logger
	sequence   atomic.Uint64
	capacity   capacityReport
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
		daemonURL:  cfg.DaemonURL,
		url:        strings.TrimSuffix(cfg.DaemonURL, "/") + "/legion/v1/claims/turn-outcome",
		bootToken:  strings.TrimSpace(string(token)),
		generation: cfg.Generation,
		client:     &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, turnTLSTimeouts)},
		clock:      cfg.clock(),
		log:        logger,
	}
}

func (r *turnReports) checkTaskDelivery(ctx context.Context, deliveryID string, launch claim.TaskLaunch) error {
	if r == nil {
		return fmt.Errorf("the daemon's task delivery authority is unavailable")
	}
	request := claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: r.bootToken},
		Generation: r.generation, DeliveryID: deliveryID, TaskLaunch: launch,
	}
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	return request.Check(ctx, r.client, r.daemonURL)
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

func (r *turnReports) turnEnded(sequence uint64, refusal string, status int, prompted bool, carried string) uint64 {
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
	if !prompted {
		request.Carried = carried
	}
	if refusal != "" {
		request.Outcome, request.Message = claim.TurnRefused, refusal
		if status >= 100 && status <= 599 {
			request.HTTPStatus = status
		}
	}
	go r.post(request)
	return sequence
}

const (
	capacityReportPeriod = 5 * time.Second
	capacityReportBound  = 3 * time.Second
)

type capacityObservation struct {
	ordinal uint64
	status  int
	at      time.Time
}

type capacityReport struct {
	mu     sync.Mutex
	seen   map[string]struct{}
	recent []capacityObservation
	count  uint64
	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
}

func (r *turnReports) capacityRefused(id string, status int) {
	if r == nil || id == "" || (status != 429 && status != 529) {
		return
	}
	c := &r.capacity
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, seen := c.seen[id]; seen {
		return
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
		c.wake = make(chan struct{}, 1)
		c.stop = make(chan struct{})
		c.done = make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel = cancel
		go r.reportCapacityRefusals(ctx)
	}
	c.seen[id] = struct{}{}
	c.count++
	if len(c.recent) == claim.MaxCapacityRefusals {
		copy(c.recent, c.recent[1:])
		c.recent = c.recent[:len(c.recent)-1]
	}
	c.recent = append(c.recent, capacityObservation{c.count, status, time.Now()})
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (r *turnReports) reportCapacityRefusals(ctx context.Context) {
	c := &r.capacity
	defer close(c.done)
	tick := time.NewTicker(capacityReportPeriod)
	defer tick.Stop()
	var sent uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.stop:
			request := r.capacityRequest()
			if request.CapacityRefusalCount > sent && len(request.CapacityRefusals) > 0 {
				r.postCapacity(ctx, request)
			}
			return
		case <-tick.C:
		case <-c.wake:
		}
		request := r.capacityRequest()
		if len(request.CapacityRefusals) > 0 && r.postCapacity(ctx, request) {
			sent = request.CapacityRefusalCount
		}
	}
}

func (r *turnReports) stopCapacityRefusals() {
	if r == nil || r.capacity.stop == nil {
		return
	}
	defer r.capacity.cancel()
	close(r.capacity.stop)
	bound := time.NewTimer(capacityReportBound)
	defer bound.Stop()
	select {
	case <-r.capacity.done:
	case <-bound.C:
	}
}

func (r *turnReports) capacityRequest() claim.ActivityRequest {
	c := &r.capacity
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	req := claim.ActivityRequest{
		BootToken: r.bootToken, Generation: r.generation, CapacityRefusalCount: c.count,
	}
	for i := len(c.recent) - 1; i >= 0; i-- {
		refusal := c.recent[i]
		age := now.Sub(refusal.at)
		if age > claim.CapacityRefusalWindow {
			break
		}
		ms := age.Milliseconds()
		req.CapacityRefusals = append(req.CapacityRefusals, claim.CapacityRefusal{
			Ordinal: refusal.ordinal, Status: refusal.status, AgeMS: &ms,
		})
	}
	return req
}

func (r *turnReports) postCapacity(ctx context.Context, report claim.ActivityRequest) bool {
	ctx, cancel := context.WithTimeout(ctx, capacityReportBound)
	defer cancel()
	body, err := json.Marshal(report)
	if err != nil {
		r.log.Printf("could not encode capacity refusals: %v", err)
		return false
	}
	url := strings.TrimSuffix(r.daemonURL, "/") + "/legion/v1/claims/activity"
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		r.log.Printf("could not construct the capacity report: %v", redact.RequestError("the daemon", url, err))
		return false
	}
	post.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(post)
	if err != nil {
		r.log.Printf("could not reach the daemon with capacity refusals: %v", redact.RequestError("the daemon", url, err))
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		r.log.Printf("the daemon refused the capacity report with HTTP %d", response.StatusCode)
		return false
	}
	return true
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
