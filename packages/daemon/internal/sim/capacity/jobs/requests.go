package jobs

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// BackgroundSchedule is the background API manifest a capacity run schedules on sim.Run's clock at
// the run's start: each caller played in the run's mode and load, at its observed instants or, for
// an interval-bounded target-load caller, over its bound's interval.
type BackgroundSchedule struct {
	Manifest        capacity.BackgroundManifest
	ManifestDigest  string
	Target          bool
	CancellerCaller string
	From, End       time.Time
}

// instTrace holds one running job instance's in-run trace placement state.
type instTrace struct {
	placement      *capacity.InstancePlacement
	afterStop      int
	ungenerated    int
	pending        int
	holdStart      time.Time
	holdEnd        *time.Time
	holdReads      []capacity.WaitRead
	frontScheduled bool
}

// scheduledReq is one request_started or response_received action placed on Model's timeline.
type scheduledReq struct {
	instance   *instance
	placed     capacity.PlacedRequest
	frontIndex int
	open       *openReq
}

// openReq tracks one emitted request_started whose response has not yet been emitted.
type openReq struct {
	instance  string
	seq       int64
	trace     string
	startedAt time.Time
	respAt    time.Time
	done      bool
}

// scheduledBg is one background_api_activity action placed on Model's timeline at the run's start.
type scheduledBg struct {
	recordedAt time.Time
	provenance string
	source     string
	record     *sim.BackgroundAPIRecord
}

// scheduleBackground puts each background API event that plays in the model's mode and load onto
// sim.Run's clock at the run's start. Background callers are input-driven, never model-driven.
func (m *Model) scheduleBackground() {
	if m.cfg.Background == nil {
		return
	}
	for _, ev := range backgroundEvents(*m.cfg.Background, string(m.cfg.Mode)) {
		m.push(&action{at: ev.at, kind: actBackground, bg: &scheduledBg{
			recordedAt: ev.recordedAt, provenance: ev.provenance, source: ev.source, record: ev.record,
		}})
	}
}

type bgEvent struct {
	at         time.Time
	recordedAt time.Time
	provenance string
	source     string
	record     *sim.BackgroundAPIRecord
}

// backgroundEvents builds the clock-ordered background_api_activity records for bg under mode,
// matching capacity.Account's caller selection (playBackground).
func backgroundEvents(bg BackgroundSchedule, mode string) []bgEvent {
	var out []bgEvent
	for _, c := range bg.Manifest.Callers {
		reader := strings.HasPrefix(c.CallerID, capacity.ReaderReadingPrefix) || strings.HasPrefix(c.CallerID, capacity.ReaderResultsPrefix)
		cancels := bg.CancellerCaller != "" && c.CallerID == bg.CancellerCaller
		if cancels && mode != string(sim.ModeRecordedSchedule) || reader && !bg.Target {
			continue
		}
		if !bg.Target || c.LoadRelation == capacity.RelationFixed {
			for _, ev := range c.ObservedEvents {
				if ev.At.Before(bg.From) || !ev.At.Before(bg.End) {
					continue
				}
				rec := &sim.BackgroundAPIRecord{
					CallerID:             c.CallerID,
					SourceManifestDigest: bg.ManifestDigest,
					PointAt:              ev.At,
					BudgetOwnerKind:      c.BudgetOwnerKind,
					BudgetOwnerID:        c.BudgetOwnerID,
					RateResource:         c.RateResource,
					RawCount:             ev.RequestCount,
					ChargedUnits:         ev.ChargedUnits,
					ChargeBound:          ev.ChargeUpperBound,
					ChargeClass:          ev.ChargeClass,
					ContentCreation:      ev.ContentCreation,
				}
				switch ev.ChargeClass {
				case capacity.ChargeFree:
					rec.FreeCount = ev.RequestCount
				case capacity.ChargeChargedREST, capacity.ChargeChargedGraphQL:
					if ev.ChargedUnits != nil || ev.ChargeUpperBound != nil {
						rec.ChargedCount = ev.RequestCount
					}
					if ev.ChargeClass == capacity.ChargeChargedGraphQL {
						rec.GraphQLPoints = ev.ChargedUnits
					}
				}
				if c.EvidenceRef != nil {
					rec.Evidence = c.EvidenceRef.Digest
				}
				out = append(out, bgEvent{
					at: ev.At, recordedAt: ev.At, provenance: sim.ProvenanceRecorded,
					source: "background:" + c.CallerID + "@" + ev.At.UTC().Format(time.RFC3339Nano),
					record: rec,
				})
			}
			continue
		}
		if c.LoadRelation == capacity.RelationBounded && c.Bound != nil {
			at := maxTime(bg.From, c.Bound.Interval.Start)
			if !at.Before(bg.End) {
				continue
			}
			var contentUnits *int64
			if n, known := c.ContentUnits(); known {
				contentUnits = new(n)
			}
			rec := &sim.BackgroundAPIRecord{
				CallerID:             c.CallerID,
				SourceManifestDigest: bg.ManifestDigest,
				IntervalStart:        c.Bound.Interval.Start,
				IntervalEnd:          c.Bound.Interval.End,
				BudgetOwnerKind:      c.BudgetOwnerKind,
				BudgetOwnerID:        c.BudgetOwnerID,
				RateResource:         c.RateResource,
				ChargeBound:          new(c.Bound.Value),
				ContentCreatingUnits: contentUnits,
				Evidence:             c.Bound.Justification,
			}
			out = append(out, bgEvent{
				at: at, provenance: sim.ProvenanceSimulated,
				source: "background:" + c.CallerID + "/bound",
				record: rec,
			})
		}
	}
	return out
}

// startRequests binds in to its trace (when Traces is configured) and schedules the intrinsic
// segment that begins at in's start onto sim.Run's clock.
func (m *Model) startRequests(in *instance, willHold bool) {
	if m.cfg.Traces == nil || in.work.Source == nil || (m.cfg.TraceKeep != nil && !m.cfg.TraceKeep[in.run.repo]) {
		return
	}
	inst := m.tracedInstance(in, willHold)
	p, err := m.cfg.Traces.StartInstance(string(m.cfg.Mode), inst)
	if err != nil {
		if m.err == nil {
			m.err = fmt.Errorf("instance %s: %w", in.id, err)
		}
		return
	}
	in.trace = &instTrace{placement: p}
	m.traced = append(m.traced, in)
	m.schedulePlaced(in, p.PlaceIntrinsicSegment(inst), in.startPlace, false)
}

// tracedInstance builds the capacity.TracedInstance view of in at the current moment. When
// openPlaceholder is true, an open ModeledWait for in.hold is included so PlaceIntrinsicSegment
// holds post-wait intrinsic requests until holdEnd runs.
func (m *Model) tracedInstance(in *instance, openPlaceholder bool) capacity.TracedInstance {
	inst := capacity.TracedInstance{
		Instance:   in.id,
		Repository: in.run.repo,
		RunID:      in.work.Source.RunID,
		RunAttempt: in.work.Source.RunAttempt,
		JobID:      in.work.Source.JobID,
		Revision:   in.run.plan.Revision,
		Start:      in.startedAt,
	}
	if in.hold != nil {
		switch {
		case in.trace != nil && !in.trace.holdStart.IsZero():
			inst.Waits = []capacity.ModeledWait{{
				Reason: in.hold.reason,
				Start:  in.trace.holdStart,
				End:    in.trace.holdEnd,
				Reads:  in.trace.holdReads,
			}}
		case openPlaceholder:
			inst.Waits = []capacity.ModeledWait{{Reason: in.hold.reason, Start: in.startedAt.Add(in.stepFrom(in.job.WaitStep))}}
		}
	}
	return inst
}

// scheduleFrontHoldRequests schedules a front-hold wait step's state-driven requests when the wait
// starts (or ends immediately at its start).
func (m *Model) scheduleFrontHoldRequests(in *instance, cause int) {
	if in.trace == nil || in.hold == nil || in.trace.frontScheduled {
		return
	}
	in.trace.frontScheduled = true
	key := waitKeyOf(in.hold.reason)
	inst := m.tracedInstance(in, false)
	m.schedulePlaced(in, in.trace.placement.PlaceFrontHold(inst, key), cause, true)
}

// scheduleApprovalReadRequests schedules one approval-hold poll read's state-driven requests.
func (m *Model) scheduleApprovalReadRequests(in *instance, readIdx, cause int) {
	if in.trace == nil || in.hold == nil {
		return
	}
	key := waitKeyOf(in.hold.reason)
	inst := m.tracedInstance(in, false)
	read := in.trace.holdReads[readIdx]
	m.schedulePlaced(in, in.trace.placement.PlaceApprovalRead(inst, key, readIdx, read), cause, false)
}

// scheduleHoldEndRequests schedules the post-wait intrinsic segment when a modeled hold ends.
func (m *Model) scheduleHoldEndRequests(in *instance, cause int) {
	if in.trace == nil || in.hold == nil {
		return
	}
	inst := m.tracedInstance(in, false)
	m.schedulePlaced(in, in.trace.placement.PlaceIntrinsicSegment(inst), cause, false)
}

// closeTraceWait closes a wait at its actual cancellation or timeout transition and releases the
// intrinsic segment after it. It never changes the job's effective stop or schedules another end.
func (m *Model) closeTraceWait(in *instance, cause int) {
	if in.trace == nil || in.trace.holdEnd != nil {
		return
	}
	in.trace.holdEnd = new(m.clock.Now())
	m.scheduleHoldEndRequests(in, cause)
}

// scheduleCheckPostRequests schedules a check-post step's state-driven requests at an early post.
func (m *Model) scheduleCheckPostRequests(in *instance, cause int) {
	if in.trace == nil {
		return
	}
	m.schedulePlaced(in, in.trace.placement.PlaceCheckPost(m.clock.Now()), cause, false)
}

// schedulePlaced puts each non-negative-offset request onto sim.Run's clock; a request whose exact
// placed instant falls before the causal transition stays pending event-contract v20 rather than
// breaking clock or cause order, named as the request's own gap (sim.JobClock.RequestIncomplete).
func (m *Model) schedulePlaced(in *instance, items []capacity.PlacedRequest, cause int, frontHold bool) {
	now := m.clock.Now()
	for i, p := range items {
		if p.At.Before(now) {
			m.clock.RequestIncomplete(in.trace.placement.PendingBeforeCause(p, now))
			continue
		}
		frontIdx := -1
		if frontHold {
			frontIdx = i
		}
		in.trace.pending++
		m.push(&action{at: p.At, kind: actRequest, instance: in, cause: cause, req: &scheduledReq{
			instance: in, placed: p, frontIndex: frontIdx,
		}})
	}
}

// doRequest emits request_started when the instance has not already been stopped before a.at and
// schedules response_received where the trace records a response.
func (m *Model) doRequest(a *action) {
	in := a.instance
	in.trace.pending--
	if a.req.frontIndex > 0 && in.trace.holdEnd != nil && a.at.After(*in.trace.holdEnd) {
		in.trace.ungenerated++
		return
	}
	if (in.cancelClass != "" || in.outcome.Conclusion == "cancelled") && !in.endAt.IsZero() && a.at.After(in.endAt) {
		in.trace.afterStop++
		return
	}
	rec := requestRecordOf(in.id, a.req.placed, m.cfg.LimitsDigest)
	place := m.clock.Emit(sim.CapacityEvent{
		Kind: sim.EventRequestStarted, Repo: in.run.repo, Copy: in.run.copy, Cause: new(a.cause), Request: rec,
	})
	open := &openReq{instance: in.id, seq: a.req.placed.RequestSeq, trace: a.req.placed.TraceID, startedAt: a.at}
	m.openReqs = append(m.openReqs, open)
	if a.req.placed.ResponseAt != nil {
		if a.req.placed.ResponseAt.Before(a.at) {
			m.clock.RequestIncomplete(in.trace.placement.PendingResponse(a.req.placed))
		} else {
			open.respAt = *a.req.placed.ResponseAt
			m.push(&action{at: open.respAt, kind: actResponse, instance: in, cause: place, req: &scheduledReq{
				instance: in, placed: a.req.placed, open: open,
			}})
		}
	}
}

// doResponse emits response_received caused by its request_started.
func (m *Model) doResponse(a *action) {
	if a.req.open != nil {
		a.req.open.done = true
	}
	in := a.instance
	rec := requestRecordOf(in.id, a.req.placed, m.cfg.LimitsDigest)
	m.clock.Emit(sim.CapacityEvent{
		Kind: sim.EventResponseReceived, Repo: in.run.repo, Copy: in.run.copy, Cause: new(a.cause), Request: rec,
	})
}

// doBackground emits one background_api_activity root event on sim.Run's clock.
func (m *Model) doBackground(a *action) {
	m.clock.Emit(sim.CapacityEvent{
		Kind: sim.EventBackgroundAPIActivity, RecordedAt: a.bg.recordedAt, Provenance: a.bg.provenance,
		Source: a.bg.source, Background: a.bg.record,
	})
}

// Contributions returns the finalized trace contributions for every started project job instance
// in start order, populated with the exact requests emitted through the seam (emitted).
func (m *Model) Contributions(emitted map[string][]capacity.PlacedRequest) []capacity.TraceContribution {
	out := make([]capacity.TraceContribution, 0, len(m.traced))
	for _, in := range m.traced {
		c := in.trace.placement.Finish(emitted[in.id], in.trace.afterStop, in.trace.ungenerated)
		c.Unreached += in.trace.pending
		out = append(out, c)
	}
	return out
}

// waitKeyOf extracts <workflow>#<job> from a WaitRecord.Reason (<workflow>#<job>#<step>).
func waitKeyOf(reason string) string {
	if i := strings.LastIndex(reason, "#"); i > 0 {
		return reason[:i]
	}
	return reason
}

// requestRecordOf converts one capacity.PlacedRequest into sim.RequestRecord, preserving all exact
// signed offsets and charge fields.
func requestRecordOf(instance string, p capacity.PlacedRequest, limitsDigest string) *sim.RequestRecord {
	r := p.Request
	var offsetNS int64
	if r.OffsetNS != nil {
		offsetNS = *r.OffsetNS
	}
	return &sim.RequestRecord{
		Instance:         instance,
		RequestSeq:       p.RequestSeq,
		TraceID:          p.TraceID,
		OffsetNS:         offsetNS,
		ResponseOffsetNS: r.ResponseOffsetNS,
		APIHost:          r.APIHost,
		Method:           r.Method,
		Route:            r.Route,
		BudgetOwnerKind:  r.BudgetOwnerKind,
		BudgetOwnerID:    r.BudgetOwnerID,
		RateResource:     r.RateResource,
		RequestCount:     r.RequestCount,
		ChargeClass:      r.ChargeClass,
		ChargedUnits:     r.ChargedUnits,
		ChargeUpperBound: r.ChargeUpperBound,
		ChargeBasis:      r.ChargeBasis,
		GraphQLCost:      r.GraphQLCost,
		RateLimit:        r.RateLimit,
		RateReset:        r.RateReset,
		ContentCreation:  r.ContentCreation,
		LimitEvidenceRef: limitsDigest,
		Part:             p.Part,
	}
}

// traceRequestFrom converts a sim.RequestRecord back into capacity.TraceRequest for seam accounting.
func traceRequestFrom(q *sim.RequestRecord) capacity.TraceRequest {
	return capacity.TraceRequest{
		APIHost:          q.APIHost,
		BudgetOwnerID:    q.BudgetOwnerID,
		BudgetOwnerKind:  q.BudgetOwnerKind,
		ChargeBasis:      q.ChargeBasis,
		ChargeClass:      q.ChargeClass,
		ChargeUpperBound: q.ChargeUpperBound,
		ChargedUnits:     q.ChargedUnits,
		ContentCreation:  q.ContentCreation,
		GraphQLCost:      q.GraphQLCost,
		Method:           q.Method,
		OffsetNS:         new(q.OffsetNS),
		RateLimit:        q.RateLimit,
		RateReset:        q.RateReset,
		RateResource:     q.RateResource,
		RequestCount:     q.RequestCount,
		RequestSeq:       q.RequestSeq,
		ResponseOffsetNS: q.ResponseOffsetNS,
		Route:            q.Route,
	}
}
