package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// capturedState is the part of a daemon's state the comparison reads, decoded from the capture in
// the daemon's own wire shape (packages/daemon/internal/api/state.go's State, Issue, ClaimView,
// SlotView, WaitingLineView and WaitingOnView; packages/contracts/fixtures/daemon-api/state.json),
// never through Dispatch's decode of it (legion.State), which is what the comparison checks.
type capturedState struct {
	Admission *struct {
		Blocked []struct {
			Issue     string   `json:"issue"`
			BlockedBy []string `json:"blockedBy"`
		} `json:"blocked"`
	} `json:"admission"`
	Issues map[string]capturedIssue `json:"issues"`
}

// capturedClaim is a role's claim, in the one field compared: where it is in its life.
type capturedClaim struct {
	State string `json:"state"`
}

// capturedIssue is one issue of the capture in the fields compared.
type capturedIssue struct {
	Phase     string         `json:"phase"`
	Architect *capturedClaim `json:"architect"`
	Workers   map[string]struct {
		Claim capturedClaim `json:"claim"`
	} `json:"workers"`
	Slot *struct {
		Index int `json:"index"`
	} `json:"slot"`
	WaitingLine *struct {
		Place  int `json:"place"`
		Length int `json:"length"`
	} `json:"waitingLine"`
	WaitingOn json.RawMessage `json:"waitingOn"`
}

// captureDisagreements reports each way the route disagrees with the capture, naming the issue. A
// defect that makes every issue disagree would print some thousands of lines, so the first
// captureDisagreementsShown are printed and the rest counted.
type captureDisagreements struct {
	details []error
	count   int
}

// captureDisagreementsShown is how many disagreements are printed in full.
const captureDisagreementsShown = 50

func (d *captureDisagreements) add(format string, args ...any) {
	d.count++
	if d.count <= captureDisagreementsShown {
		d.details = append(d.details, fmt.Errorf(format, args...))
	}
}

func (d *captureDisagreements) err() error {
	if d.count > captureDisagreementsShown {
		d.details = append(d.details, fmt.Errorf("... and %d more disagreements with the capture, %d in all", d.count-captureDisagreementsShown, d.count))
	}
	return errors.Join(d.details...)
}

// capturedProject is the one project every key of the capture names, the prefix before its first
// `-`: a daemon keeps the records of its own project only, so a capture of two is no one daemon's
// state.
func capturedProject(keys []string) (string, error) {
	projects := map[string]int{}
	for _, key := range keys {
		project, _, found := strings.Cut(key, "-")
		if !found || project == "" {
			return "", fmt.Errorf("the capture holds the key %q, which names no project", key)
		}
		projects[project]++
	}
	if len(projects) != 1 {
		return "", fmt.Errorf("the capture's keys name the projects %v, want the one project of one daemon's state", projects)
	}
	project, _, _ := strings.Cut(keys[0], "-")
	return project, nil
}

// capturedJSON is raw decoded, or nil for a member the daemon left out or sent null.
func capturedJSON(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value any
	err := json.Unmarshal(raw, &value)
	return value, err
}

// compareCapturedIssue holds key's answer to the capture's record of it, C-1 to C-6. C-6 compares
// the answer's waiting_on with the capture's waitingOn through the seven members the answer names
// (answerWaitOf): the capture's gateVersion with the answer's gate_version, and so on, and no
// member of another name.
func compareCapturedIssue(report *captureDisagreements, key string, issue capturedIssue, blockedBy []string, answer wireLegionIssue) {
	if !answer.Configured {
		report.add("C-1 %s: the answer is not configured, and its project names the capture's server as its daemon", key)
	}
	state := answer.State
	if state == nil {
		report.add("C-1 %s: the answer's state is null, want the capture's phase %q", key, issue.Phase)
		return
	}
	if state.Phase != issue.Phase {
		report.add("C-1 %s: the phase is %q, want the capture's %q", key, state.Phase, issue.Phase)
	}
	// A claim whose state is empty is no claim: the daemon writes PhaseView.Claim's zero value for
	// a role that has a phase row and no claim row.
	want := []string{}
	if issue.Architect != nil && issue.Architect.State != "" {
		want = append(want, "architect="+issue.Architect.State)
	}
	for role, worker := range issue.Workers {
		if worker.Claim.State != "" {
			want = append(want, role+"="+worker.Claim.State)
		}
	}
	got := []string{}
	for _, role := range state.Roles {
		got = append(got, role.Role+"="+role.State)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		report.add("C-2 %s: the roles are %v, want the capture's %v", key, got, want)
	}
	switch {
	case issue.Slot == nil && state.Slot != nil:
		report.add("C-3 %s: the answer holds slot %d, and the capture's issue holds none", key, *state.Slot)
	case issue.Slot != nil && !sameLegionValue(state.Slot, &issue.Slot.Index):
		report.add("C-3 %s: the slot is %s, want the capture's %d", key, showLegionValue(state.Slot), issue.Slot.Index)
	}
	var line *wireLegionWaitingLine
	if issue.WaitingLine != nil {
		line = &wireLegionWaitingLine{Place: issue.WaitingLine.Place, Length: issue.WaitingLine.Length}
	}
	if !sameLegionValue(state.WaitingLine, line) {
		report.add("C-4 %s: the waiting line is %s, want the capture's %s", key, showLegionValue(state.WaitingLine), showLegionValue(line))
	}
	if !slices.Equal(state.BlockedBy, blockedBy) {
		report.add("C-5 %s: blocked_by is %v, want the capture's admission.blocked entry %v", key, state.BlockedBy, blockedBy)
	}
	wantWait, err := capturedJSON(issue.WaitingOn)
	if err != nil {
		report.add("C-6 %s: decode the capture's waitingOn %s: %v", key, issue.WaitingOn, err)
		return
	}
	if daemon, isObject := wantWait.(map[string]any); isObject {
		wantWait = answerWaitOf(daemon)
	}
	gotWait, err := capturedJSON(state.WaitingOn)
	if err != nil {
		report.add("C-6 %s: decode the answer's waiting_on %s: %v", key, state.WaitingOn, err)
		return
	}
	if !reflect.DeepEqual(gotWait, wantWait) {
		report.add("C-6 %s: waiting_on decodes to %v, want the capture's waitingOn %s under the answer's names, %v", key, gotWait, issue.WaitingOn, wantWait)
	}
}

// MeasureLegionCapture compares one daemon state capture to each issue's Dispatch API response
// and to one board response. Capture it with `legion state --json --operator-token-file <file>`.
// The input must carry daemon.stateSeq, daemon.stateId, and settings.dispatch_url for the
// production whole read. The PostgreSQL URL must allow creation of a scratch database.
func MeasureLegionCapture(ctx context.Context, out io.Writer, databaseURL, corpusPath string) error {
	if corpusPath == "" {
		return errors.New("--corpus must name a capture of a daemon's GET /legion/v1/state")
	}
	raw, err := os.ReadFile(corpusPath)
	if err != nil {
		return fmt.Errorf("read the capture --corpus names: %w", err)
	}
	var captured capturedState
	if err := json.Unmarshal(raw, &captured); err != nil {
		return fmt.Errorf("the capture %s is not a daemon's state document: %w", corpusPath, err)
	}
	keys := slices.Sorted(maps.Keys(captured.Issues))
	if len(keys) == 0 {
		return fmt.Errorf("the capture %s holds no issue, so nothing would be compared", corpusPath)
	}
	project, err := capturedProject(keys)
	if err != nil {
		return err
	}
	return withLegionMeasurementDatabase(ctx, databaseURL, func(database *store.Store, _ string) error {
		return withLegionMeasurementServer(ctx, database, func(handler http.Handler, _ *server) error {
			return measureLegionCapture(ctx, out, handler, database, raw, captured, keys, project)
		})
	})
}

func measureLegionCapture(ctx context.Context, out io.Writer, handler http.Handler, database *store.Store, raw []byte, captured capturedState, keys []string, project string) error {
	if err := legionMeasurementProject(ctx, handler, project); err != nil {
		return err
	}
	// Seed every captured key in one statement; setup must scale to the entire capture.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, rank, priority, parent_key, created_by)
		select captured.key, $2, split_part(captured.key, '-', 2)::int, 'The captured issue ' || captured.key,
			'in_progress', lpad(split_part(captured.key, '-', 2), 12, '0'), null, null,
			'{"kind":"user","id":"alice"}'::jsonb
		from unnest($1::text[]) as captured(key)
	`, keys, project); err != nil {
		return fmt.Errorf("seed the captured issues: %w", err)
	}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer daemon.Close()
	if err := legionMeasurementNameDaemon(ctx, handler, project, daemon.URL); err != nil {
		return err
	}
	setting, err := legion.GetSettings(ctx, database.Pool, project)
	if err != nil {
		return fmt.Errorf("read the Legion setting of %s: %w", project, err)
	}
	if err := legion.ReadWhole(ctx, database.Pool, setting, legion.ReadReasonStart); err != nil {
		return fmt.Errorf("read the daemon of %s whole: %w", project, err)
	}
	var ok bool
	var failure *string
	if err := database.Pool.QueryRow(ctx, `
		select ok, error from legion_reads where project = $1 order by read_at desc, id desc limit 1
	`, project).Scan(&ok, &failure); err != nil {
		return fmt.Errorf("read the whole read's record: %w", err)
	}
	if !ok {
		return fmt.Errorf("the whole read of the capture failed: %s", deref(failure))
	}

	blockers := map[string][]string{}
	if captured.Admission != nil {
		for _, blocked := range captured.Admission.Blocked {
			blockers[blocked.Issue] = blocked.BlockedBy
		}
	}
	report := &captureDisagreements{}
	answers := make(map[string]wireLegionIssue, len(keys))
	took := make([]time.Duration, 0, len(keys))
	waiting := 0
	for _, key := range keys {
		began := time.Now()
		rawAnswer, err := legionMeasurementRequest(ctx, handler, http.MethodGet, "/api/v1/issues/"+key+"/legion", nil, http.StatusOK)
		took = append(took, time.Since(began))
		if err != nil {
			return err
		}
		answer, err := readLegionWire(rawAnswer)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if err := checkLegionNames(key, answer); err != nil {
			return err
		}
		answers[key] = answer
		issue := captured.Issues[key]
		if value, err := capturedJSON(issue.WaitingOn); err == nil && value != nil {
			waiting++
		}
		blockedBy := blockers[key]
		if blockedBy == nil {
			blockedBy = []string{}
		}
		compareCapturedIssue(report, key, issue, blockedBy, answer)
	}
	// C-7: one board answer, each card of which agrees with its issue's answer.
	boardRaw, err := legionMeasurementRequest(ctx, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/board", nil, http.StatusOK)
	if err != nil {
		return err
	}
	var board legionBoardResponse
	if err := json.Unmarshal(boardRaw, &board); err != nil {
		return fmt.Errorf("decode the board of %s: %w", project, err)
	}
	cards := 0
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards++
			answer, held := answers[card.Key]
			if !held {
				report.add("C-7 the board carries a card for %s, which the capture does not hold", card.Key)
				continue
			}
			for _, disagreement := range legionCardDisagreements(card, answer) {
				report.add("C-7 %s", disagreement)
			}
		}
	}

	slices.Sort(took)
	median := took[len(took)/2]
	if len(took)%2 == 0 {
		median = (took[len(took)/2-1] + took[len(took)/2]) / 2
	}
	_, writeErr := fmt.Fprintf(out, "compared %d issues of the %d the capture holds, and %d cards of one board answer\n"+
		"the capture is %d bytes; %d of its issues carry a waitingOn\n"+
		"one GET /api/v1/issues/{key}/legion took %s at the median and %s at the most\n",
		len(answers), len(captured.Issues), cards, len(raw), waiting, median, took[len(took)-1])
	return errors.Join(report.err(), writeErr)
}
