package legion

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

type agentPodRow struct {
	SessionID string `json:"session_id"`
	AgentPod
}

type AgentPod struct {
	Pod              string   `json:"pod"`
	State            string   `json:"state" enum:"running,restarting,killed_for_memory,evicted,pending,ended,unknown"`
	Restarts         *int64   `json:"restarts"`
	CPUCores         *float64 `json:"cpu_cores"`
	CPULimitCores    *float64 `json:"cpu_limit_cores"`
	MemoryBytes      *float64 `json:"memory_bytes"`
	MemoryLimitBytes *float64 `json:"memory_limit_bytes"`
	DiskBytes        *float64 `json:"disk_bytes"`
	DiskLimitBytes   *float64 `json:"disk_limit_bytes"`
	MeasuredAt       *string  `json:"measured_at"`
	LastTurnAt       *string  `json:"last_turn_at"`
	TurnsReadAt      *string  `json:"turns_read_at"`
	SpendUSD         *float64 `json:"spend_usd"`
	SpendReadAt      *string  `json:"spend_read_at"`
	LogsURL          *string  `json:"logs_url"`
}

type agentPodsQuery struct {
	routing.PageQuery `dispatch:"private"`
	ID                []string `query:"id"`
}

func (s *Server) listAgentPods(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentPodsQuery](r)
	if err := core.CheckAgentStatesQuery(core.AgentStatesQuery{PageQuery: query.PageQuery, ID: query.ID}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if s.Deps.PodView == nil {
		routing.WriteJSON(w, http.StatusOK, core.PageOf([]agentPodRow{}, query.PageQuery))
		return
	}
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	named := make(map[string]struct{}, len(query.ID))
	for _, id := range query.ID {
		named[id] = struct{}{}
	}
	ids := make([]string, 0, len(named))
	for _, session := range roster.Sessions {
		if _, ok := named[session.SessionID]; ok {
			ids = append(ids, session.SessionID)
			delete(named, session.SessionID)
		}
	}
	ctx, visibility, err := s.AgentRowsVisibility(r.Context(), w, roster, ids, ids)
	if err != nil {
		s.writePodsUndecided(w, r, err)
		return
	}
	rows, waited, unread := s.PodsOf(ctx, w, visibility, ids)
	seen := func(id string) bool { return visibility.Seen[id] }
	if waited {
		if ctx, err = s.CallerAfterWait(ctx); err == nil {
			visibility, err = s.RosterVisibilityAfterWait(ctx, ids, visibility)
		}
		if err != nil {
			s.writePodsUndecided(w, r, err)
			return
		}
	}
	shown, err := apiaccess.Of(s.Server).ShownAgents(ctx, roster, ids, visibility)
	if err != nil {
		s.writePodsUndecided(w, r, err)
		return
	}
	rows = slices.DeleteFunc(rows, func(row agentPodRow) bool { return !slices.Contains(shown, row.SessionID) })
	if err := unread; err != nil && slices.ContainsFunc(ids, seen) {
		failed, message := "dispatch: cannot read the bound pods' series", podSeriesUnavailable
		if visibility.BindingErr != nil {
			failed = "dispatch: cannot read the pod bindings for the pods' series"
		}
		if errors.Is(err, podview.ErrNoLocations) {
			message = "this Dispatch reads no pods: DISPATCH_POD_VIEW_LOCATIONS names no cluster/namespace pair"
		}
		if !accesslog.ClosedByClient(w, err) {
			s.Log().WarnContext(r.Context(), failed,
				core.RefusalConversionFields(r, err, apicode.PodViewUnavailable.Name(), apicode.PodViewUnavailable.Status())...)
		}
		core.WriteError(w, r, apicode.PodViewUnavailable, message)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(rows, query.PageQuery))
}

// writePodsUndecided answers a request whose caller's projects could not be read. A caller who left ended the read of the
// pods too, so that is no fault of this server.
func (s *Server) writePodsUndecided(w http.ResponseWriter, r *http.Request, err error) {
	if accesslog.ClosedByClient(w, err) {
		core.WriteError(w, r, apicode.PodViewUnavailable, podSeriesUnavailable)
		return
	}
	s.WriteHandlerError(w, r, err)
}

// PodsOf answers the pod of each session of ids that the caller sees and that runs in one, ordered by
// session_id, and whether their series took a wait. An error says why no pod could be read, and is for the caller to log
// with what it answers.
func (s *Server) PodsOf(ctx context.Context, w http.ResponseWriter, visibility core.RosterVisibility, ids []string) (rows []agentPodRow, waited bool, err error) {
	seen := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !visibility.Seen[id] })
	if visibility.BindingErr != nil && len(seen) > 0 {
		return nil, false, visibility.BindingErr
	}
	sessions := make([]podview.Session, 0, len(seen))
	for _, id := range seen {
		if binding, ok := visibility.Bindings[id]; ok {
			sessions = append(sessions, podview.Session{ID: id, Binding: binding})
		}
	}
	if len(sessions) == 0 {
		return []agentPodRow{}, false, nil
	}
	slices.SortFunc(sessions, func(left, right podview.Session) int { return strings.Compare(left.ID, right.ID) })
	readings, stored := s.Deps.PodView.StoredReadings(sessions)
	if !stored {
		httpanswer.DeclareReadBound(w, core.PodViewReadBound)
		if readings, err = s.Deps.PodView.Read(ctx, sessions); err != nil {
			return nil, true, err
		}
	}
	rows = make([]agentPodRow, 0, len(readings))
	for _, reading := range readings {
		rows = append(rows, agentPodRowOf(reading))
	}
	return rows, !stored, nil
}

const podSeriesUnavailable = "the pods' series could not be read from Cloud Monitoring"

func agentPodRowOf(reading podview.Reading) agentPodRow {
	row := agentPodRow{SessionID: reading.SessionID, AgentPod: AgentPod{
		Pod: reading.Pod, State: string(reading.State), Restarts: reading.Restarts,
		CPUCores: reading.CPUCores, CPULimitCores: reading.CPULimitCores,
		MemoryBytes: reading.MemoryBytes, MemoryLimitBytes: reading.MemoryLimit,
		DiskBytes: reading.DiskBytes, DiskLimitBytes: reading.DiskLimit,
		MeasuredAt: podReadTime(reading.MeasuredAt), LastTurnAt: apiform.TimestampPtr(reading.LastTurnAt),
		TurnsReadAt: podReadTime(reading.TurnsReadAt), SpendReadAt: podReadTime(reading.SpendReadAt),
	}}
	if !reading.SpendReadAt.IsZero() {
		row.SpendUSD = reading.SpendUSD
	}
	if reading.LogsURL != "" {
		row.LogsURL = &reading.LogsURL
	}
	return row
}

func podReadTime(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	return apiform.TimestampPtr(&at)
}

var agentPodsDescription = "The pod of each named session that runs in one, for the Agents page: each session whose id an id " +
	"parameter names, 1 to " + strconv.Itoa(contracts.KnownSessionsMax) + " values, that the copy of the Envoy listener's session list " +
	"GET /api/v1/agents lists for the caller. " + core.AgentRosterScope + " The protected Sandbox metric must record " +
	"that exact session id and name one pod in DISPATCH_POD_VIEW_LOCATIONS. " +
	"A missing, ambiguous or unreadable-to-the-caller session has no item. Items are ordered by session_id. " +
	"Each item holds session_id, pod and state, one of running, restarting " +
	"(a container waiting to start, or one restarted in the last 15 minutes), killed_for_memory (a kill for memory of one " +
	"of its containers counted in the last hour), evicted (an eviction counted in the last hour), pending, ended or unknown " +
	"(no phase in Cloud Monitoring); restarts; cpu_cores and cpu_limit_cores, memory_bytes and memory_limit_bytes, and " +
	"disk_bytes and disk_limit_bytes, the pod's use against its limits from Kubernetes' metrics in Cloud Monitoring, " +
	"except that each disk figure is null unless the kubelet gives it for every claim it sums, a claim it names in " +
	"neither reading being in neither sum, a named volume with more than one claim has neither figure, and disk_bytes is null " +
	"where the kubelet reads a claim's use as 0, as it reads every raw block claim, " +
	"except where DISPATCH_POD_VIEW_DISK_VOLUME names a volume with one such claim, kube-state-metrics names one uid for the pod " +
	"and DISPATCH_POD_VIEW_GUEST_DISK_USED has a reading of that uid: then the guest's latest reading is disk_bytes, and " +
	"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL's latest reading of that uid, where it has one, disk_limit_bytes in place of the claim's size, " +
	"all read at measured_at and kept at most a minute; last_turn_at, the session's newest model call in the model gateway's " +
	"calls of the last seven days, read at turns_read_at; spend_usd, the session's model spend by root session in the " +
	"spend table, read at spend_read_at; and logs_url, the pod's logs in Cloud Logging. A null figure is one its source " +
	"did not give. The spend and the last calls are BigQuery reads that run in the background, at most hourly for the " +
	"spend and every five minutes for the calls, so a session named for the first time has null read times until that " +
	"read ends. An unconfigured deployment returns no items. A failed binding read, including a configured pod view " +
	"with no locations, returns 503 POD_VIEW_UNAVAILABLE only if the caller can already see a requested session. " +
	"A failed series read for a visible, bound pod also returns this refusal, except a failed or slow read of the guest's " +
	"disk: a failed read of its used bytes leaves disk_bytes null, and of its total leaves disk_limit_bytes the claim's " +
	"size, or null where the kubelet gives none."
