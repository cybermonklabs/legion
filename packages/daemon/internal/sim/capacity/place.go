package capacity

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// TracedInstance is one job instance a capacity run played, as trace placement reads it: its
// identity, its repository, the recorded source job it stands for (in recorded-schedule mode the
// recorded job itself, in a simulated mode the source job its intrinsic work came from), the
// revision its run ran at ("" where the run names none), its start on the run's clock, the
// effective stop of an instance a cancel stopped (nil where none did), each state-dependent wait
// the run modeled for it, and the moment of each early post its check-post step made.
type TracedInstance struct {
	Instance   string
	Repository string
	RunID      int64
	RunAttempt int
	JobID      int64
	Revision   string
	Start      time.Time
	Stop       *time.Time
	Waits      []ModeledWait
	Posts      []time.Time
}

// ModeledWait is one state-dependent wait the run modeled for an instance, as its job_wait_changed
// records give it: the step that waits, <workflow>#<job>#<step> (sim.WaitRecord.Reason), when it
// began, when it ended (nil where it had not ended by the run's end), and each read it made, with
// the count of jobs the instance's run attempt listed then.
type ModeledWait struct {
	Reason string
	Start  time.Time
	End    *time.Time
	Reads  []WaitRead
}

// WaitRead is one read of a modeled wait: its moment, and how many jobs the instance's run attempt
// listed then (each that had become ready).
type WaitRead struct {
	At     time.Time
	Listed int
}

// waitOf is the instance's modeled wait of the wait step whose key is <workflow>#<job>.
func (inst TracedInstance) waitOf(key string) *ModeledWait {
	for i := range inst.Waits {
		if len(inst.Waits[i].Reason) > len(key) && inst.Waits[i].Reason[:len(key)+1] == key+"#" {
			return &inst.Waits[i]
		}
	}
	return nil
}

// PlacedRequest is one traced request on the run's clock: its trace and sequence, its start, its
// response (nil where the trace has none, which stays unknown), the request as the trace holds it,
// with its charge and budget, and, in a simulated mode, its part.
type PlacedRequest struct {
	TraceID    string
	RequestSeq int64
	At         time.Time
	ResponseAt *time.Time
	Request    TraceRequest
	Part       string
}

// PlacedBound is a bounded contribution of a trace, never presented as observed: the pages of a
// modeled hold read beyond the pages any traced read took, at the read's moment, with the traced
// request whose route and budget they share, their requests (pages times the most attempts a
// traced page took), their units (those requests times the highest charge observed on the route),
// and the basis.
type PlacedBound struct {
	TraceID  string
	At       time.Time
	Request  TraceRequest
	Requests int64
	Units    int64
	Basis    string
}

// The states of an instance's trace contribution.
const (
	ContributionComplete   = "complete"
	ContributionIncomplete = "incomplete"
)

// TraceContribution is one instance's traced requests: the trace that serves it ("" where none
// does), complete or incomplete with each reason (Gaps names the budget key of the requests each
// concerns), its requests placed on the run's clock and its bounded contributions, the requests of
// its trace left unplaced because their time or part is unknown, the requests not generated
// because they fall after the instance's effective stop, the intrinsic requests after a modeled
// wait that had not ended by the run's end, and the state-driven requests no modeled wait or check
// post of the instance generated.
// UnplacedResponses counts responses whose original instants precede their emitted requests,
// separately from unplaced request starts.
type TraceContribution struct {
	Instance          string
	Repository        string
	TraceID           string
	Status            string
	Reasons           []string
	Gaps              []ContributionGap
	Requests          []PlacedRequest
	Bounds            []PlacedBound
	Unplaced          int
	UnplacedResponses int
	AfterStop         int
	Unreached         int
	Ungenerated       int
}

// ContributionGap is one reason a contribution is incomplete, with the budget key of each request
// it concerns, the request's own attribution triple. A complete key (BudgetKey.exclusive) leaves
// that budget alone incomplete; an unknown owner or a null rate resource proves no such scope, so
// the accounting leaves incomplete each budget the request may have charged (BudgetKey.mayCharge),
// its own labelled key among them. None named is every budget, as for a job with no trace, which
// could charge any.
type ContributionGap struct {
	Reason  string
	Budgets []BudgetKey
}

// gap makes the contribution incomplete for reason, concerning requests counted under budgets
// (every budget where none is named).
func (c *TraceContribution) gap(reason string, budgets ...BudgetKey) {
	c.Status = ContributionIncomplete
	c.Reasons = append(c.Reasons, reason)
	c.Gaps = append(c.Gaps, ContributionGap{Reason: reason, Budgets: budgets})
}

// Budget is the budget the request is charged to.
func (r TraceRequest) Budget() BudgetKey {
	k := BudgetKey{OwnerKind: r.BudgetOwnerKind, OwnerID: r.BudgetOwnerID}
	if r.RateResource != nil {
		k.Resource = *r.RateResource
	}
	return k
}

// Place puts each instance's trace on the run's clock under mode: the trace bound to the
// instance's source job (selected by its source binding, never by a job's name, and never the
// cheapest of several). In recorded-schedule mode each request starts at the collected started_at
// of the job the trace's inventory_job_id names plus its offset_ns, and its response at that origin
// plus its response_offset_ns. In a simulated mode each request plays by its part (Segment): an
// intrinsic one on the instance's own clock (intrinsicAt), a state-driven one generated by the
// modeled wait or check post that makes it (playState), and a timing-incomplete one in neither,
// named. Offsets keep their sign and their nanoseconds, and a request with no response keeps none.
// A request that starts after an instance's effective stop is not generated; one already started
// keeps its observed or unknown response. An instance with no trace, a trace that is incomplete or
// refused, and a request with no offset make that instance's contribution incomplete, naming it,
// and the other instances are placed all the same. A trace whose run's proven revision is not the
// revision the instance's run ran at is refused.
func (s TraceSet) Place(mode string, instances []TracedInstance) ([]TraceContribution, error) {
	out := make([]TraceContribution, 0, len(instances))
	for _, inst := range instances {
		c := TraceContribution{Instance: inst.Instance, Repository: inst.Repository, Status: ContributionComplete, Requests: []PlacedRequest{}}
		source := fmt.Sprintf("job %d of run %d attempt %d", inst.JobID, inst.RunID, inst.RunAttempt)
		t, found := s.traceOf(inst.Repository, inst.RunID, inst.RunAttempt, inst.JobID)
		if !found {
			c.gap(fmt.Sprintf("instance %s: no trace of its source %s", inst.Instance, source))
			out = append(out, c)
			continue
		}
		c.TraceID = t.Job.TraceID
		if t.Status != TraceBound {
			c.Unplaced = len(t.Job.Requests)
			c.gap(fmt.Sprintf("instance %s: trace %s of its source %s is %s: %s", inst.Instance, t.Job.TraceID, source, t.Status, t.Reason))
			out = append(out, c)
			continue
		}
		if mode != modeRecordedSchedule && t.Revision != "" && inst.Revision != "" && t.Revision != inst.Revision {
			return nil, fmt.Errorf("instance %s runs at revision %s, and trace %s of its source %s was recorded at proven revision %s", inst.Instance, inst.Revision,
				t.Job.TraceID, source, t.Revision)
		}
		requests := slices.Clone(t.Job.Requests)
		slices.SortFunc(requests, func(a, b TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
		state := map[string][]TraceRequest{}
		for _, r := range requests {
			if r.OffsetNS == nil {
				c.Unplaced++
				c.gap(fmt.Sprintf("instance %s: request %d of trace %s has no offset, so its time is unknown", inst.Instance, r.RequestSeq, t.Job.TraceID), r.Budget())
				continue
			}
			offset := time.Duration(*r.OffsetNS)
			if mode == modeRecordedSchedule {
				c.place(t, r, t.Inventory.Started.Add(offset), "", inst.Stop)
				continue
			}
			seg := t.segmentOf(r.RequestSeq)
			switch seg.Part {
			case PartStateDriven:
				state[seg.Step] = append(state[seg.Step], r)
			case PartIntrinsic:
				at, why, reached := intrinsicAt(t, inst, offset)
				switch {
				case why != "":
					c.Unplaced++
					c.gap(fmt.Sprintf("instance %s: request %d of trace %s is timing-incomplete: %s", inst.Instance, r.RequestSeq, t.Job.TraceID, why), r.Budget())
				case !reached:
					c.Unreached++
				default:
					c.place(t, r, at, PartIntrinsic, inst.Stop)
				}
			default:
				c.Unplaced++
				c.gap(fmt.Sprintf("instance %s: request %d of trace %s is timing-incomplete: %s", inst.Instance, r.RequestSeq, t.Job.TraceID, seg.Reason), r.Budget())
			}
		}
		for _, st := range t.Steps {
			if held := state[st.Name]; len(held) > 0 {
				c.playState(t, inst, st, held)
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// place puts request r of trace t at at, its response at its recorded gap after it, unless at
// falls after the instance's effective stop.
func (c *TraceContribution) place(t BoundTrace, r TraceRequest, at time.Time, part string, stop *time.Time) {
	if stop != nil && at.After(*stop) {
		c.AfterStop++
		return
	}
	p := PlacedRequest{TraceID: t.Job.TraceID, RequestSeq: r.RequestSeq, At: at, Request: r, Part: part}
	if r.ResponseOffsetNS != nil {
		p.ResponseAt = new(at.Add(time.Duration(*r.ResponseOffsetNS - *r.OffsetNS)))
	}
	c.Requests = append(c.Requests, p)
}

// intrinsicAt is the moment an intrinsic request recorded at offset plays on the instance's own
// clock: the instance's start plus the offset, less the recorded span of each wait step of the
// source job that ran and ended at or before the request, plus the instance's modeled duration of
// each of those waits (none where the instance modeled no such wait). Where the instance models a
// wait whose step the source job skipped, a request it reaches after that wait begins is
// timing-incomplete, and why says so; where a modeled wait before the request had not ended by the
// run's end, the request is not reached.
func intrinsicAt(t BoundTrace, inst TracedInstance, offset time.Duration) (time.Time, string, bool) {
	at := inst.Start.Add(offset)
	for _, st := range t.Steps {
		if st.WaitKey == "" {
			continue
		}
		w := inst.waitOf(st.WaitKey)
		switch {
		case !st.Ran:
			if w != nil && !at.Before(w.Start) {
				return time.Time{}, fmt.Sprintf("the instance models the wait %q, which its source job skipped, so the request has no place after it", st.Name), false
			}
		case !st.Known:
			return time.Time{}, fmt.Sprintf("the collected steps do not place the wait step %q", st.Name), false
		case st.To <= offset:
			at = at.Add(st.From - st.To)
			if w != nil {
				if w.End == nil {
					return time.Time{}, "", false
				}
				at = at.Add(w.End.Sub(w.Start))
			}
		}
	}
	return at, "", true
}

// playState generates the state-driven requests of step st from the run's modeled state, never at
// their recorded offsets: ci-ok's hold makes its first request (its one REST read) at the modeled
// hold's start, at its recorded distance from the step's start, and each later one the same way
// where it falls inside the modeled hold, since its polls spend no REST budget and end with it; the
// large pull request's hold replays at each modeled read the request group one traced read made
// (the traced reads in turn), every page and attempt, with the pages beyond any traced read's
// bounded (holdReadBounds); a check post makes its requests at each modeled early post, at their
// recorded distance from the step's end. Requests no modeled wait or post generates are counted,
// never placed.
func (c *TraceContribution) playState(t BoundTrace, inst TracedInstance, st StateStep, requests []TraceRequest) {
	offset := func(r TraceRequest) time.Duration { return time.Duration(*r.OffsetNS) }
	switch st.Kind {
	case StateCheckPost:
		if len(inst.Posts) == 0 {
			c.Ungenerated += len(requests)
		}
		for _, post := range inst.Posts {
			for _, r := range requests {
				c.place(t, r, post.Add(offset(r)-st.To), PartStateDriven, inst.Stop)
			}
		}
	case WaitRuleApproval:
		w := inst.waitOf(st.WaitKey)
		if w == nil || len(w.Reads) == 0 {
			c.Ungenerated += len(requests)
			return
		}
		reads := traceReads(requests)
		for k, read := range w.Reads {
			group := reads[k%len(reads)]
			for _, r := range group {
				c.place(t, r, read.At.Add(offset(r)-offset(group[0])), PartStateDriven, inst.Stop)
			}
			if inst.Stop == nil || !read.At.After(*inst.Stop) {
				c.holdReadBounds(t, inst, reads, read)
			}
		}
	default:
		w := inst.waitOf(st.WaitKey)
		if w == nil {
			c.Ungenerated += len(requests)
			return
		}
		for i, r := range requests {
			at := w.Start.Add(offset(r) - st.From)
			if i > 0 && w.End != nil && at.After(*w.End) {
				c.Ungenerated++
				continue
			}
			c.place(t, r, at, PartStateDriven, inst.Stop)
		}
	}
}

// traceReads is the large pull request hold's traced requests, in request order, as the reads that
// made them: a request that starts a hold poll (LargePullRequestHoldPoll) or more after the one
// before it begins the next read, since the hold sleeps that long between its reads.
func traceReads(requests []TraceRequest) [][]TraceRequest {
	var reads [][]TraceRequest
	for i, r := range requests {
		if i == 0 || time.Duration(*r.OffsetNS-*requests[i-1].OffsetNS) >= LargePullRequestHoldPoll {
			reads = append(reads, nil)
		}
		reads[len(reads)-1] = append(reads[len(reads)-1], r)
	}
	return reads
}

// holdReadBounds bounds the pages of a modeled read beyond those the traced reads took: the
// run's listed jobs take ⌈listed/LargePullRequestHoldPerPage⌉ pages, at least one; a traced read's
// pages are its distinct routes and a route it requests again is a retry; the pages beyond the
// most any traced read took are bounded at that page count times the most attempts a traced page
// took times the highest charge observed on the route. Where a traced request's charge is not
// known, the bound is not either, and the contribution is incomplete for its budget.
func (c *TraceContribution) holdReadBounds(t BoundTrace, inst TracedInstance, reads [][]TraceRequest, read WaitRead) {
	traced, attempts := 0, int64(1)
	var charge int64
	unknown := ""
	for _, group := range reads {
		pages := map[string]int64{}
		for _, r := range group {
			pages[r.Route]++
			attempts = max(attempts, pages[r.Route])
			units, known := chargeOf(r)
			if !known && unknown == "" {
				unknown = fmt.Sprintf("request %d's charge is not known", r.RequestSeq)
			}
			charge = max(charge, units)
		}
		traced = max(traced, len(pages))
	}
	pages := max(1, (read.Listed+LargePullRequestHoldPerPage-1)/LargePullRequestHoldPerPage)
	extra := int64(pages - traced)
	if extra <= 0 {
		return
	}
	first := reads[0][0]
	if unknown != "" {
		c.gap(fmt.Sprintf("instance %s: the hold read at %s lists %d jobs, %d pages beyond the traced reads of trace %s, and their bound is not known: %s", inst.Instance,
			stamp(read.At), read.Listed, extra, t.Job.TraceID, unknown), first.Budget())
		return
	}
	c.Bounds = append(c.Bounds, PlacedBound{TraceID: t.Job.TraceID, At: read.At, Request: first, Requests: extra * attempts, Units: extra * attempts * charge,
		Basis: fmt.Sprintf("the run lists %d jobs at %d to a page, %d pages, and trace %s's reads took at most %d: %d pages beyond them, times %d attempts, the most a traced page took, "+
			"times %d, the highest charge observed on the route", read.Listed, LargePullRequestHoldPerPage, pages, t.Job.TraceID, traced, extra, attempts, charge)})
}

// chargeOf is the units a request is charged against its budget's primary limit, and whether they
// are known: a free request's none; a GraphQL query's cost, a request's proven units, or else its
// justified upper bound.
func chargeOf(r TraceRequest) (int64, bool) {
	switch {
	case r.ChargeClass == ChargeFree:
		return 0, true
	case r.GraphQLCost != nil:
		return *r.GraphQLCost, true
	case r.ChargedUnits != nil:
		return *r.ChargedUnits, true
	case r.ChargeUpperBound != nil:
		return *r.ChargeUpperBound, true
	}
	return 0, false
}

// InstancePlacement holds one running job instance's trace binding and segment state so the job
// model can schedule each segment's requests onto sim.Run's clock as that segment begins, using
// the exact same placement arithmetic as TraceSet.Place (intrinsicAt, traceReads, holdReadBounds).
type InstancePlacement struct {
	mode            string
	t               BoundTrace
	bound           bool
	contrib         TraceContribution
	intrinsic       []TraceRequest
	stateByStep     map[string][]TraceRequest
	placedIntrinsic map[int64]bool
	placedState     map[string]bool
}

// StartInstance binds inst to its trace in s under mode and classifies each request by segment
// without placing any segment yet.
func (s TraceSet) StartInstance(mode string, inst TracedInstance) (*InstancePlacement, error) {
	p := &InstancePlacement{
		mode:            mode,
		contrib:         TraceContribution{Instance: inst.Instance, Repository: inst.Repository, Status: ContributionComplete, Requests: []PlacedRequest{}},
		stateByStep:     map[string][]TraceRequest{},
		placedIntrinsic: map[int64]bool{},
		placedState:     map[string]bool{},
	}
	source := fmt.Sprintf("job %d of run %d attempt %d", inst.JobID, inst.RunID, inst.RunAttempt)
	t, found := s.traceOf(inst.Repository, inst.RunID, inst.RunAttempt, inst.JobID)
	if !found {
		p.contrib.gap(fmt.Sprintf("instance %s: no trace of its source %s", inst.Instance, source))
		return p, nil
	}
	p.t, p.contrib.TraceID = t, t.Job.TraceID
	if t.Status != TraceBound {
		p.contrib.Unplaced = len(t.Job.Requests)
		p.contrib.gap(fmt.Sprintf("instance %s: trace %s of its source %s is %s: %s", inst.Instance, t.Job.TraceID, source, t.Status, t.Reason))
		return p, nil
	}
	if mode != modeRecordedSchedule && t.Revision != "" && inst.Revision != "" && t.Revision != inst.Revision {
		return nil, fmt.Errorf("instance %s runs at revision %s, and trace %s of its source %s was recorded at proven revision %s", inst.Instance, inst.Revision,
			t.Job.TraceID, source, t.Revision)
	}
	p.bound = true
	requests := slices.Clone(t.Job.Requests)
	slices.SortFunc(requests, func(a, b TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
	for _, r := range requests {
		if r.OffsetNS == nil {
			p.contrib.Unplaced++
			p.contrib.gap(fmt.Sprintf("instance %s: request %d of trace %s has no offset, so its time is unknown", inst.Instance, r.RequestSeq, t.Job.TraceID), r.Budget())
			continue
		}
		if mode == modeRecordedSchedule {
			p.intrinsic = append(p.intrinsic, r)
			continue
		}
		seg := t.segmentOf(r.RequestSeq)
		switch seg.Part {
		case PartStateDriven:
			p.stateByStep[seg.Step] = append(p.stateByStep[seg.Step], r)
		case PartIntrinsic:
			p.intrinsic = append(p.intrinsic, r)
		default:
			p.contrib.Unplaced++
			p.contrib.gap(fmt.Sprintf("instance %s: request %d of trace %s is timing-incomplete: %s", inst.Instance, r.RequestSeq, t.Job.TraceID, seg.Reason), r.Budget())
		}
	}
	return p, nil
}

// TraceID is the bound trace's identity, or "" where the instance has none.
func (p *InstancePlacement) TraceID() string { return p.contrib.TraceID }

// placedOf builds one PlacedRequest from r at instant at without filtering by stop.
func (p *InstancePlacement) placedOf(r TraceRequest, at time.Time, part string) PlacedRequest {
	out := PlacedRequest{TraceID: p.t.Job.TraceID, RequestSeq: r.RequestSeq, At: at, Request: r, Part: part}
	if r.ResponseOffsetNS != nil {
		out.ResponseAt = new(at.Add(time.Duration(*r.ResponseOffsetNS - *r.OffsetNS)))
	}
	return out
}

// RecordedRequests places every recorded-schedule request of the bound trace at its collected
// inventory start plus its signed offset.
func (p *InstancePlacement) RecordedRequests(stop *time.Time) []PlacedRequest {
	if !p.bound {
		return nil
	}
	var out []PlacedRequest
	for _, r := range p.intrinsic {
		at := p.t.Inventory.Started.Add(time.Duration(*r.OffsetNS))
		if stop != nil && at.After(*stop) {
			p.contrib.AfterStop++
			continue
		}
		out = append(out, p.placedOf(r, at, ""))
	}
	return out
}

// PlaceIntrinsicSegment places every not-yet-placed intrinsic request whose wait dependencies in
// inst have ended, using intrinsicAt. Requests behind an still-open wait remain unplaced until a
// later call after that wait ends.
func (p *InstancePlacement) PlaceIntrinsicSegment(inst TracedInstance) []PlacedRequest {
	if !p.bound {
		return nil
	}
	var out []PlacedRequest
	for _, r := range p.intrinsic {
		if p.placedIntrinsic[r.RequestSeq] {
			continue
		}
		at, why, reached := intrinsicAt(p.t, inst, time.Duration(*r.OffsetNS))
		switch {
		case why != "":
			p.placedIntrinsic[r.RequestSeq] = true
			p.contrib.Unplaced++
			p.contrib.gap(fmt.Sprintf("instance %s: request %d of trace %s is timing-incomplete: %s", inst.Instance, r.RequestSeq, p.t.Job.TraceID, why), r.Budget())
		case !reached:
		default:
			p.placedIntrinsic[r.RequestSeq] = true
			out = append(out, p.placedOf(r, at, PartIntrinsic))
		}
	}
	return out
}

// PlaceFrontHold places the state-driven requests of a front-hold wait step (WaitRuleFront) when
// that wait begins on inst.
func (p *InstancePlacement) PlaceFrontHold(inst TracedInstance, waitKey string) []PlacedRequest {
	if !p.bound {
		return nil
	}
	w := inst.waitOf(waitKey)
	if w == nil {
		return nil
	}
	var out []PlacedRequest
	for _, st := range p.t.Steps {
		if st.WaitKey != waitKey || st.Kind == WaitRuleApproval || st.Kind == StateCheckPost {
			continue
		}
		reqs := p.stateByStep[st.Name]
		if len(reqs) == 0 {
			continue
		}
		p.placedState[st.Name] = true
		for i, r := range reqs {
			at := w.Start.Add(time.Duration(*r.OffsetNS) - st.From)
			if i > 0 && w.End != nil && at.After(*w.End) {
				p.contrib.Ungenerated++
				continue
			}
			out = append(out, p.placedOf(r, at, PartStateDriven))
		}
	}
	return out
}

// PlaceApprovalRead places the state-driven requests of one poll read of an approval-hold step
// (WaitRuleApproval) and records its extra-page bound.
func (p *InstancePlacement) PlaceApprovalRead(inst TracedInstance, waitKey string, readIndex int, read WaitRead) []PlacedRequest {
	if !p.bound {
		return nil
	}
	var out []PlacedRequest
	for _, st := range p.t.Steps {
		if st.WaitKey != waitKey || st.Kind != WaitRuleApproval {
			continue
		}
		reqs := p.stateByStep[st.Name]
		if len(reqs) == 0 {
			continue
		}
		p.placedState[st.Name] = true
		reads := traceReads(reqs)
		group := reads[readIndex%len(reads)]
		for _, r := range group {
			at := read.At.Add(time.Duration(*r.OffsetNS - *group[0].OffsetNS))
			out = append(out, p.placedOf(r, at, PartStateDriven))
		}
		p.contrib.holdReadBounds(p.t, inst, reads, read)
	}
	return out
}

// PlaceCheckPost places the state-driven requests of an early check post at post.
func (p *InstancePlacement) PlaceCheckPost(post time.Time) []PlacedRequest {
	if !p.bound {
		return nil
	}
	var out []PlacedRequest
	for _, st := range p.t.Steps {
		if st.Kind != StateCheckPost {
			continue
		}
		reqs := p.stateByStep[st.Name]
		if len(reqs) == 0 {
			continue
		}
		p.placedState[st.Name] = true
		for _, r := range reqs {
			at := post.Add(time.Duration(*r.OffsetNS) - st.To)
			out = append(out, p.placedOf(r, at, PartStateDriven))
		}
	}
	return out
}

// PendingBeforeCause records a request whose exact placed instant precedes its causal transition.
// The placed-minus-cause delta is distinct from the original signed source offset.
func (p *InstancePlacement) PendingBeforeCause(q PlacedRequest, cause time.Time) string {
	reason := fmt.Sprintf("instance %s: request %d of trace %s falls before its causal transition (placed-minus-cause delta %d ns, raw offset %d ns, pending event-contract v20)",
		p.contrib.Instance, q.RequestSeq, q.TraceID, q.At.Sub(cause), *q.Request.OffsetNS)
	p.contrib.Unplaced++
	p.contrib.gap(reason, q.Request.Budget())
	return reason
}

// PendingResponse retains the original response offset but reports a response that v19 cannot
// emit after its request at its actual instant. It is not a missing request or an invented response.
func (p *InstancePlacement) PendingResponse(q PlacedRequest) string {
	reason := fmt.Sprintf("instance %s: response to request %d of trace %s precedes its request (response-minus-request delta %d ns, request offset %d ns, response offset %d ns)",
		p.contrib.Instance, q.RequestSeq, q.TraceID, q.ResponseAt.Sub(q.At), *q.Request.OffsetNS, *q.Request.ResponseOffsetNS)
	p.contrib.UnplacedResponses++
	p.contrib.gap(reason, q.Request.Budget())
	return reason
}

// Finish finalizes the contribution's counts from the requests actually emitted on the run's clock
// (emitted), plus any requests skipped after an effective stop or after a front hold ended.
func (p *InstancePlacement) Finish(emitted []PlacedRequest, afterStop, ungenerated int) TraceContribution {
	c := p.contrib
	c.AfterStop += afterStop
	c.Ungenerated += ungenerated
	if p.bound && p.mode != modeRecordedSchedule {
		for _, r := range p.intrinsic {
			if !p.placedIntrinsic[r.RequestSeq] {
				c.Unreached++
			}
		}
		for _, st := range p.t.Steps {
			if reqs := p.stateByStep[st.Name]; len(reqs) > 0 && !p.placedState[st.Name] {
				c.Ungenerated += len(reqs)
			}
		}
	}
	c.Requests = emitted
	if c.Requests == nil {
		c.Requests = []PlacedRequest{}
	}
	return c
}
