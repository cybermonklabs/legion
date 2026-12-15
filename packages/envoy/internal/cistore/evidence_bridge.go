package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// listedPull is the one pull request whose record a write of its head writes (writeHead): its
// number, the source its record is marked as written by (marked), and the listing the write names
// it by, nil where the record keeps its own (a claim's bridge, bridgeBeforeClaim).
type listedPull struct {
	number  string
	source  writeSource
	listing *Listing
}

// naming is the pull request number a write's observation names, by a listing of now from
// source: a webhook's pull_requests (byWebhook) or Dispatch's read of the open pull request
// (byRead). An observation that names none (a workflow run's event) names nil.
func (s *Store) naming(number string, source writeSource) *listedPull {
	if number == "" {
		return nil
	}
	by := listedByRead
	if source == byWebhook {
		by = listedByWebhook
	}
	return &listedPull{number: number, source: source, listing: &Listing{By: by, At: s.clock.Now().UnixMilli()}}
}

// evidenceHeadOf is the head an observation is of, as the evidence record keys it.
func evidenceHeadOf(o contracts.CIObservation) cievidence.Head {
	return cievidence.Head{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA}
}

// headWriteKind distinguishes the events that do not name a pull request. Only a commit status can
// start a series without requesting a read, or update the records of pull requests already listed:
// statusEventOnly is a status whose delivery does not show that no branch is at its commit, and
// statusOffBranchHeads one whose delivery lists branches that contain its commit and none at it
// (StatusObservation.NoBranchHead).
type headWriteKind uint8

const (
	listedWrite headWriteKind = iota
	workflowEventOnly
	statusEventOnly
	statusOffBranchHeads
)

// writeHead is each source write of a head with an evidence bucket (Store.Record, recordRuns,
// recordSuite, recordStatus, bridgeBeforeClaim), all of it within ctx and RecordWait:
//
//  1. It reads each pull request's record of the head the bucket holds (headRecords).
//  2. In one change of the head's evidence record (changeEvidence) it folds those records' checks,
//     suites and statuses into it by check-run id first (the bridge, bridge), which seeds the
//     evidence record where the store holds none, never made or gone, then fold's observation,
//     and then the concluded runs those records carry, met with the runs as fold left them
//     (takeCarriedFrom); the change renews the head's read request where the head it leaves owes a
//     read. Where the write names no pull request (pull nil) and the bucket holds no record of a
//     pull request that may be at the head, a series that defers its read defers it still
//     (statusesAlone), and so does a series a commit status starts without a pull request.
//  3. It writes, from the evidence record (settlementFrom), the record of pull, the one pull
//     request the newest listing names, and makes it where there is none. Every other record of
//     the head is read and bridged, never written: GitHub's pull_requests names each pull request
//     that carries the head and the webhook makes one observation of each, so a pull request no
//     observation names (closed, or moved on to another head) gets no new settlement, as the
//     build before never writes a record its observation does not name. For statusEventOnly, no
//     observation of the status names a pull request, so it writes each record of the head the
//     first step read, by the listing and the webhook mark that record keeps: a status settles
//     again each pull request a listing named for that commit, and no other. For
//     statusOffBranchHeads, GitHub lists every branch that contains the commit, one to nine of
//     them, and none was at it when GitHub made the status, so no pull request from a branch of the
//     repository was at the commit then: each record of it is of a pull request a push moved on or
//     that closed, whose settlement there no reader uses, or of a fork's head that a branch of the
//     repository contains and has moved past. None is written, so none settles again; such a
//     record takes the status at the next write that names its pull request at the commit, as does
//     a pull request a push brought back to the commit before GitHub delivered the status. An empty
//     list, which a fork's head and a commit a force push left in no branch both give, says
//     nothing, so its status is statusEventOnly. A pull request a push moved on therefore still
//     settles again at the commit where the delivery cannot say it moved: another branch, such as
//     a second pull request's, is still at the commit; the push left the commit in no branch;
//     GitHub made the status before the push and delivered it after; or the list holds 10
//     branches. Any other write that names none (a workflow run's event: pull nil) writes no
//     record. A read answer is written by writeAnswer.
//  4. Where a change of this call committed and a record write it made then committed, and the
//     series knows that record's pull request from no bridge, it adds the pull request to the
//     series' written key (recordWritten). A change that committed nothing, a record write that
//     failed or lost its race, and a process that stops between the two add nothing, so a record
//     of that pull request that a writer of the build before then makes is first bridged, and
//     Option X guards it (bridgeRecord).
//
// A pull request's record that another writer wrote between the first step and the last with what
// the evidence record lacks is not written over (settlementFrom): the steps run again, with no fold
// since the evidence record has taken it, so its runs reach the evidence record before this build
// writes the record. It answers the evidence record as it stands and whether the write changed it
// or a pull request's record. With no evidence bucket it writes nothing.
func (s *Store) writeHead(ctx context.Context, head cievidence.Head, pull *listedPull, fold func(*evidenceValue, uint64) bool, kind headWriteKind) (evidenceValue, bool, error) {
	if !s.evidence.Opened() {
		return evidenceValue{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	changed, committed := false, false
	for {
		if err := ctx.Err(); err != nil {
			return evidenceValue{}, changed, err
		}
		records, err := s.headRecords(ctx, head)
		if err != nil {
			return evidenceValue{}, changed, err
		}
		atHead := records
		if kind == statusOffBranchHeads {
			atHead = nil
		}
		take := fold
		value, took, err := s.changeEvidence(ctx, head, func(value *evidenceValue, seq uint64) bool {
			// Check inside the fence, before bridging. A series may expire between attempts.
			if kind == workflowEventOnly && value.Seq == 0 {
				return false
			}
			deferring := pull == nil && len(atHead) == 0 && value.defersRead(kind == statusEventOnly || kind == statusOffBranchHeads)
			bridged := value.bridge(records, seq)
			folded := take != nil && take(value, seq)
			carried := value.takeCarriedFrom(records, seq)
			released := value.settleDeferredRead(deferring)
			return bridged || folded || carried || released
		})
		if err != nil {
			return evidenceValue{}, changed, err
		}
		changed, committed = changed || took, committed || took
		fold = nil
		again := false
		write := func(target *listedPull) error {
			stale := false
			wrote, err := s.update(ctx, head.Owner, head.Repo, target.number, head.SHA, "", s.marked(target.source, s.settlementFrom(value, target.listing, &stale)))
			if err != nil {
				return err
			}
			changed, again = changed || wrote, again || stale
			if committed && wrote && !stale && !value.knowsPull(target.number) {
				if err := s.recordWritten(ctx, head, value.Series, target.number); err != nil {
					s.logger.Slog().Warn("ci written key not recorded", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "number", target.number, "series", value.Series, "error", err.Error())
				}
			}
			return nil
		}
		switch {
		case pull != nil:
			err = write(pull)
		case kind == statusEventOnly:
			for i := range records {
				if err = write(&listedPull{number: records[i].Number, source: byRead}); err != nil {
					break
				}
			}
		}
		if err != nil {
			return value, changed, err
		}
		if !again {
			return value, changed, nil
		}
	}
}

// writeAnswer is the write of a read answer of head (recordAnswer, RecordUnreadable), within ctx and
// RecordWait: writeHead's first two steps -- the bridge of each pull request's record of the head,
// then fold, then the concluded runs those records carry (takeCarriedFrom) -- in one change of the
// head's evidence record (changeSource). It names no pull request, so it writes no pull request's
// record, and it renews no read request: an answer renews one only
// for a cause newer than its boundary, which its caller does. fold takes the value, the change's
// sequence and whether such a cause stands in the attempt deciding the change: the snapshot's source
// sequence (headSnapshot.sourceSeq, an expiry receipt's among them) past boundary, or input that
// attempt's own bridge took in, which a pull request's record keeps with no sequence to compare. It
// answers the value and that flag as the attempt that committed left them: what an attempt the head
// fence refused bridged is no cause, since the attempt after it decides on the head afresh.
func (s *Store) writeAnswer(ctx context.Context, head cievidence.Head, boundary uint64, fold func(value *evidenceValue, seq uint64, newer bool) bool) (evidenceValue, bool, error) {
	if !s.evidence.Opened() {
		return evidenceValue{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	records, err := s.headRecords(ctx, head)
	if err != nil {
		return evidenceValue{}, false, err
	}
	newer := false
	change, err := s.changeSource(ctx, head, func(value *evidenceValue, seq, before uint64) bool {
		if value.Seq == 0 {
			// Making an answer-created series creates no obligation. Keep only the reason an
			// existing series owed, or one this attempt's bridge introduces below.
			value.AskReason = ""
		}
		bridged := value.bridge(records, seq)
		newer = bridged || before > boundary
		folded := fold(value, seq, newer)
		carried := value.takeCarriedFrom(records, seq)
		newer = newer || carried
		return bridged || folded || carried
	})
	if err != nil {
		return evidenceValue{}, false, err
	}
	return change.value, newer, nil
}

// headRecords reads each pull request's record of head the bucket holds, in pull request order: one
// scan of the bucket's keys of the head (Key's owner, repository and SHA, with any pull request),
// within ctx, each value decoded as the copy decodes a record (decodeState), so a retired head
// record, a value stored under a key its identity does not build and one that does not decode are
// passed over. No request key (five tokens) and no read request of the contract (cievidence.AskKey,
// five tokens) matches the four-token pattern.
func (s *Store) headRecords(ctx context.Context, head cievidence.Head) ([]State, error) {
	keys := cievidence.Segment(head.Owner) + "." + cievidence.Segment(head.Repo) + ".*." + cievidence.Segment(head.SHA)
	var records []State
	_, err := kvwatch.ScanExistingKeys(ctx, s.kv(), keys, "head records", RecordWait, s.logger.Slog(), func(entry kvwatch.Entry) error {
		st, keep, err := decodeState(entry)
		if err == nil && keep && st.Owner == head.Owner && st.Repo == head.Repo && st.SHA == head.SHA {
			records = append(records, st)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b State) int { return comparePullNumbers(a.Number, b.Number) })
	return records, nil
}

// comparePullNumbers orders two pull request numbers as numbers, and as text where either is not
// one.
func comparePullNumbers(a, b string) int {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	if errA != nil || errB != nil || x == y {
		return strings.Compare(a, b)
	}
	if x < y {
		return -1
	}
	return 1
}

// bridgeBeforeClaim folds key's record into its head's evidence record before this build claims it
// (ClaimSettlement), as before each write, and restores the record from live evidence
// (bridgeRead): a record the build before wrote may hold a run, a suite or a status the evidence
// record lacks or holds at an earlier state, or lack what the evidence record holds, such as
// another App's newest run of a name. Where bridgeRead writes the record again, or finds it moved
// since its read, this answers true, since the snapshot the claim expected has moved. A record
// with nothing to bridge or restore, and a key the bucket holds no record at, answer false, the
// first once the head's read request is renewed where the head owes a read (bridgeRead). The
// reads are the stream leaders', within RecordWait.
func (s *Store) bridgeBeforeClaim(key string) (bool, error) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := s.kv().GetFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, jetstream.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return false, err
	}
	return s.bridgeRead(ctx, st)
}

// bridgeBeforePublish folds st, the record the authorization point read and is about to publish
// (ClaimStillHeld, publish), into its head's evidence record and restores it from live evidence, as
// before a claim: where bridgeRead writes it again, or finds it moved, this answers true, so the
// caller reads it again before it publishes, within RecordWait.
func (s *Store) bridgeBeforePublish(st State) (bool, error) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	return s.bridgeRead(ctx, st)
}

// bridgeRead writes st, a pull request's record as a leader read gave it, again from its head's
// evidence record (writeHead), by the listing the record keeps rather than one of now, where any of
// three predicates holds; the last two stay outside accountsFor, which keeps its meaning of whether
// the evidence record holds what st holds:
//
//   - the evidence record does not account for st whole (accountsFor);
//   - the publish gate: a completed entry of st whose own run the evidence record holds unresolved
//     or guarded (gatesPublish). Restoration subsumes it on every schedule; it stays as the
//     authorization point's local guard of that invariant;
//   - restoration from live evidence (restores): with active evidence, st is a record the build
//     before wrote last, or its readiness, groups, snapshot or marker differ from the record the
//     evidence derives for it.
//
// It answers true where it wrote, since the snapshot a claim or a publish expected has moved; true
// too where the write found nothing to write, since the record the store held then was no longer
// st, a race the caller settles by reading again. Where no predicate holds nothing is written and
// the head's read request is renewed while the head owes a read (renewAsk), as after any source
// write, so a claim or a publish after a bridge whose process ended before it renewed the request
// renews it: it answers false all the same, and the claim or the publish goes on, unless the
// renewal failed, whose error is then the bridge's. A restored record is one no predicate holds of,
// so a claim or a publish after it goes on: no unchanged record is written again.
func (s *Store) bridgeRead(ctx context.Context, st State) (bool, error) {
	head := cievidence.Head{Owner: st.Owner, Repo: st.Repo, SHA: st.SHA}
	value, _, err := s.readEvidence(ctx, head)
	if err != nil {
		return false, err
	}
	if value.accountsFor(st) && !value.gatesPublish(st) && !s.restores(value, st) {
		if value.AskReason != "" {
			return false, s.renewAsk(ctx, head, value.AskReason)
		}
		return false, nil
	}
	_, _, err = s.writeHead(ctx, head, &listedPull{number: st.Number, source: byRead}, nil, listedWrite)
	return true, err
}

// restores reports whether st, a pull request's record value accounts for, is written again from
// value before a claim or a publish (bridgeRead): value is active evidence (Seq above 0), and the
// write from it (settlementFrom) changes st where st is a record the build before wrote last
// (derivedExt nil), or changes st's readiness, groups, snapshot or marker where this build derived
// st. A write of a derived record that would change only Ext's EvidenceSeq or Listing, or a
// check's App, restores nothing. With no active evidence the bridge's own guards hold the record
// (Option X), and this restores nothing.
func (s *Store) restores(value evidenceValue, st State) bool {
	if value.Seq == 0 {
		return false
	}
	derived, stale := st, false
	if !s.settlementFrom(value, nil, &stale)(&derived) {
		return stale
	}
	if derivedExt(st.Ext) == nil {
		return true
	}
	return settlementReady(st) != settlementReady(derived) || st.Hash() != derived.Hash() ||
		!maps.Equal(groupsOf(st, settledPlacement(st)), groupsOf(derived, settledPlacement(derived))) ||
		!slices.Equal(st.Ext.UnresolvedRuns, derived.Ext.UnresolvedRuns)
}

// bridge folds each pull request's record of records into value, by check-run id and in R3's order
// (CompareRun, CompareStatus), in pull request order, at the version seq, as the model's
// bridgedRecord seeds a new series and bridgeEntry takes each settlement entry. A run, a status or a
// suite value already holds at that state changes nothing, so a record derived from value folds to
// no change. A run or a status value takes only from such a record is held for a read
// (askForHeldRuns): the record the build before wrote keeps none of its other fields. A guard the
// bridge seeds (bridgeRecord) asks a read too. Each record's pull request joins the series'
// BridgedPulls, which stays only where the change commits.
func (value *evidenceValue) bridge(records []State, seq uint64) bool {
	changed := false
	for _, st := range records {
		if value.bridgeRecord(st, seq) {
			changed = true
		}
		value.BridgedPulls = addPull(value.BridgedPulls, st.Number)
	}
	if changed {
		value.askForHeldRuns()
		if value.guardSeeded != "" && value.AskReason == "" {
			value.AskReason = askGuarded
		}
	}
	return changed
}

// bridgeRecord folds one pull request's record st into value (bridge): each check entry, each of its
// Ext's OtherRuns with a check-run id, each suite, and each status of its statuses and of its Ext's
// AllStatuses, each in the order of its key, and last each concluded run its checks carry, which is
// no run of its own (takeCarriedOf). An entry in progress with no conclusion is a display
// (displayed), folded by bridgeDisplay; every other entry is a source fact, folded by bridgeRun. It
// seeds a guard at seq of each entry's run where the series holds no proof of it (seedGuard): a run
// st's marker names (RecordExt.UnresolvedRuns), and, where the build before wrote st last
// (derivedExt nil), every run of st (Option X) where value is no active evidence (Seq 0, a series
// this change makes) or the series knows st from no bridge or write of its own (knowsPull), since
// such a record may predate the series. A proof counts only from a read at or above the version of
// the constraint the bridge imports: S1 (FirstSeq) for a marker, which an earlier series may have
// set, and for a record the series' first change bridges; seq for a record of the build before
// bridged later, which may hold a stale completion it saw at any time. A display seeds nothing by
// itself. Where st predates the series -- the series' first change bridges it, or this build derived
// it from an earlier series (its EvidenceSeq below FirstSeq) -- and the series took no whole read
// yet, it anchors the whole-read hold at S1 (BridgedAt), once: a change of its own where nothing else
// changes.
func (value *evidenceValue) bridgeRecord(st State, seq uint64) bool {
	changed := false
	ext := derivedExt(st.Ext)
	first := value.Seq == 0
	legacy, legacyReason, legacyProof := false, guardByLegacyRecord, value.FirstSeq
	switch {
	case ext != nil:
	case first:
		legacy, legacyProof = true, seq
	case !value.knowsPull(st.Number):
		legacy, legacyReason, legacyProof = true, guardByLateRecord, seq
	}
	if value.BridgedAt == 0 && value.WholeReadAt == 0 {
		switch {
		case value.Seq == 0:
			value.BridgedAt, changed = seq, true
		case ext != nil && ext.EvidenceSeq < value.FirstSeq:
			value.BridgedAt, changed = value.FirstSeq, true
		}
	}
	takeCheck := func(name string, check Check) {
		if check.CheckRunID == 0 {
			return
		}
		incoming := bridgedRun(name, check)
		if displayed(check) {
			if value.bridgeDisplay(incoming, seq) {
				changed = true
			}
		} else if value.bridgeRun(incoming, seq) {
			changed = true
		}
		reason, proof := "", value.FirstSeq
		switch {
		case legacy:
			reason, proof = legacyReason, legacyProof
		case ext != nil && slices.Contains(ext.UnresolvedRuns, check.CheckRunID):
			reason = guardByMarker
		}
		if reason != "" && value.seedGuard(int64(check.CheckRunID), seq, reason, proof) {
			changed = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(st.Checks)) {
		check := st.Checks[name]
		takeCheck(name, check)
	}
	for _, id := range slices.Sorted(maps.Keys(st.Suites)) {
		if value.bridgeSuite(st.Suites[id]) {
			changed = true
		}
	}
	for _, name := range statusContexts(st.Statuses) {
		if value.bridgeStatus(st.Statuses[name]) {
			changed = true
		}
	}
	if st.Ext != nil {
		for _, run := range st.Ext.OtherRuns {
			takeCheck(run.Name, run)
		}
		for _, name := range statusContexts(st.Ext.AllStatuses) {
			if value.bridgeStatus(st.Ext.AllStatuses[name].Status) {
				changed = true
			}
		}
	}
	if value.takeCarriedOf(st, seq) {
		changed = true
	}
	return changed
}

// displayed reports whether check, a pull request's record's entry, is a display rather than a
// source fact: in progress with no conclusion, from any record. This build projects every run
// it holds unresolved or guarded so (projectedCheck), and once a record holds no Ext an entry the
// build before wrote of a real in-progress observation cannot be told from that projection, so no
// such entry is taken as a run's progress (R3). A completed entry with a conclusion, and one of a
// status before the start, are source facts.
func displayed(check Check) bool {
	return check.Status == string(cievidence.RunInProgress) && check.Conclusion == ""
}

// bridgeDisplay folds incoming, a run a pull request's record displays in progress with no
// conclusion (displayed, bridgedRun), into value. Against a run value holds it changes nothing --
// no status, conclusion, provenance or hold -- but the App id of a run held with none. A run value
// lacks is taken as a lower bound, held: queued, with no time, and the version seq that bridged it
// kept in LowerBounds until a source observation or read confirms it (takeRun). Bridged again, it is
// a run value holds, so it changes nothing and its bound stays the earliest.
func (value *evidenceValue) bridgeDisplay(incoming cievidence.CheckRun, seq uint64) bool {
	i := sort.Search(len(value.Record.CheckRuns), func(i int) bool { return value.Record.CheckRuns[i].ID >= incoming.ID })
	if i < len(value.Record.CheckRuns) && value.Record.CheckRuns[i].ID == incoming.ID {
		current := &value.Record.CheckRuns[i]
		if current.Held && current.AppID <= 0 && incoming.AppID > 0 {
			// The record learned the App of a run held without one.
			current.AppID = incoming.AppID
			return true
		}
		return false
	}
	incoming.Status, incoming.Conclusion = cievidence.RunQueued, ""
	incoming.StartedAt, incoming.CompletedAt = time.Time{}, time.Time{}
	stampEvidenceRun(&incoming, seq)
	value.Record.CheckRuns = slices.Insert(value.Record.CheckRuns, i, incoming)
	if value.LowerBounds == nil {
		value.LowerBounds = map[int64]uint64{}
	}
	value.LowerBounds[incoming.ID] = seq
	return true
}

// accountsFor reports whether value holds every run, suite and status st holds at its state, so
// the bridge would fold st to no change. It changes nothing of value.
func (value evidenceValue) accountsFor(st State) bool {
	trial := value.clone()
	return !trial.bridgeRecord(st, value.Seq+1)
}

// clone is value with its own copy of each slice and map the bridge changes, so a trial fold
// (accountsFor) leaves value as it is.
func (value evidenceValue) clone() evidenceValue {
	value.Record.CheckRuns = slices.Clone(value.Record.CheckRuns)
	value.Record.Statuses = slices.Clone(value.Record.Statuses)
	value.TerminalStatuses = slices.Clone(value.TerminalStatuses)
	value.HeldStatuses = slices.Clone(value.HeldStatuses)
	value.Suites = maps.Clone(value.Suites)
	value.EqualReads = maps.Clone(value.EqualReads)
	value.Guards = maps.Clone(value.Guards)
	value.LowerBounds = maps.Clone(value.LowerBounds)
	value.LastFull = maps.Clone(value.LastFull)
	value.BridgedPulls = slices.Clone(value.BridgedPulls)
	return value
}

// bridgedRun is the run a pull request's check entry, keyed name, stands for: its check-run id, App
// id where the entry has one, name, URL, status and conclusion, and the one time the entry keeps
// (ObservedAt: the completion of a completed run, else its start), held, since the build before's
// entry keeps no App slug, output, suite or workflow event and a held time it lacks matches any.
func bridgedRun(name string, check Check) cievidence.CheckRun {
	if check.Name != "" {
		name = check.Name
	}
	run := cievidence.CheckRun{
		ID: int64(check.CheckRunID), AppID: evidenceNumber(check.AppID), Name: name, URL: check.URL,
		Status: cievidence.RunStatus(check.Status), Conclusion: cievidence.Conclusion(check.Conclusion), Held: true,
	}
	at := parseEvidenceTime(check.ObservedAt)
	if run.Status == cievidence.RunCompleted {
		run.CompletedAt = at
	} else {
		run.StartedAt = at
	}
	return run
}

// bridgeRun folds incoming, a source fact a pull request's record holds (bridgedRun), into value by
// its check-run id: a run value lacks is taken, held; one value holds at the same status and
// conclusion is no change, since the entry keeps one of the run's times, but for the App id of a run
// held with none; otherwise CompareRun orders it, as takeRun orders an observation. A newer state is
// taken held, with what value knew of the run that a state does not change (its App, URL, slug,
// suite and workflow event), ends any lower bound of it, and keeps the whole state it replaced as the
// run's last full row (keepLastFull). It takes no start: GitHub moves a run's start when the run
// starts, so a queued state's start is not the completion's, and a held time left unknown matches
// the completion's own when it arrives. A differing completion leaves the run unresolved (unresolve).
func (value *evidenceValue) bridgeRun(incoming cievidence.CheckRun, seq uint64) bool {
	i := sort.Search(len(value.Record.CheckRuns), func(i int) bool { return value.Record.CheckRuns[i].ID >= incoming.ID })
	if i == len(value.Record.CheckRuns) || value.Record.CheckRuns[i].ID != incoming.ID {
		stampEvidenceRun(&incoming, seq)
		value.Record.CheckRuns = slices.Insert(value.Record.CheckRuns, i, incoming)
		return true
	}
	current := value.Record.CheckRuns[i]
	if current.Status == incoming.Status && current.Conclusion == incoming.Conclusion {
		if current.Held && current.AppID <= 0 && incoming.AppID > 0 {
			// The build before's record learned the App of a run held without one.
			value.Record.CheckRuns[i].AppID = incoming.AppID
			return true
		}
		return false
	}
	comparison := current
	if read, ok := value.EqualReads[current.ID]; ok {
		comparison.Read = &read
	}
	switch cievidence.CompareRun(comparison, incoming) {
	case cievidence.Newer:
		if incoming.AppID <= 0 {
			incoming.AppID = current.AppID
		}
		if incoming.URL == "" {
			incoming.URL = current.URL
		}
		incoming.AppSlug, incoming.CheckSuiteID, incoming.WorkflowEvent = current.AppSlug, current.CheckSuiteID, current.WorkflowEvent
		delete(value.EqualReads, incoming.ID)
		delete(value.LowerBounds, incoming.ID)
		stampEvidenceRun(&incoming, seq)
		value.keepLastFull(current, incoming)
		value.Record.CheckRuns[i] = incoming
		return true
	case cievidence.Unresolved:
		return value.unresolve(i, incoming, seq)
	default:
		return false
	}
}

// bridgeSuite folds a suite a pull request's record holds into value by its id: one value lacks, or
// holds only a workflow event of, is taken; one value holds is replaced only by a newer state, as
// foldSuite orders an observation (CompareRun, by the status GitHub reported: reportedStatus).
func (value *evidenceValue) bridgeSuite(suite Suite) bool {
	if suite.ID == "" {
		return false
	}
	current, exists := value.Suites[suite.ID]
	if exists && current.Status != "" {
		if current.Suite == suite {
			return false
		}
		incoming := cievidence.CheckRun{ID: evidenceNumber(suite.ID), Status: cievidence.RunStatus(reportedStatus(suite)), Conclusion: cievidence.Conclusion(suite.Conclusion), CompletedAt: parseEvidenceTime(suite.ObservedAt)}
		held := cievidence.CheckRun{ID: incoming.ID, Status: cievidence.RunStatus(reportedStatus(current.Suite)), Conclusion: cievidence.Conclusion(current.Conclusion), CompletedAt: parseEvidenceTime(current.ObservedAt)}
		if cievidence.CompareRun(held, incoming) != cievidence.Newer {
			return false
		}
	}
	if value.Suites == nil {
		value.Suites = map[string]evidenceSuite{}
	}
	current.Suite = suite
	value.Suites[suite.ID] = current
	return true
}

// bridgeStatus folds a status a pull request's record holds into value by its context, ordered by
// CompareStatus. The record keeps no GitHub id or creator of it, so where it becomes the context's
// newest status the context is held for a read (HeldStatuses), as a held run is; the same status
// value holds with its id is the older, and changes nothing.
func (value *evidenceValue) bridgeStatus(status Status) bool {
	incoming := cievidence.Status{Context: status.Context, State: cievidence.StatusState(status.State), CreatedAt: parseEvidenceTime(status.CreatedAt), TargetURL: status.URL, Description: status.Description}
	if incoming.Context == "" {
		return false
	}
	changed := false
	if takeEvidenceStatus(&value.Record.Statuses, incoming, false) {
		changed = true
		if !slices.Contains(value.HeldStatuses, incoming.Context) {
			value.HeldStatuses = append(value.HeldStatuses, incoming.Context)
			slices.Sort(value.HeldStatuses)
		}
	}
	if contracts.TerminalStatusState(status.State) && takeEvidenceStatus(&value.TerminalStatuses, incoming, false) {
		changed = true
	}
	return changed
}

// pullFields is what a pull request's record takes from the head's evidence record
// (evidenceValue.pullFields): its checks, suites and statuses, each entry as the build before's fold
// of the same runs writes it, and its Ext.
type pullFields struct {
	checks   map[string]Check
	suites   map[string]Suite
	statuses map[string]Status
	ext      RecordExt
}

// pullFields is the evidence fields of a pull request's record, current, from value:
//
//   - checks: for each name, the whole run of highest check-run id (cievidence.NewestRunOfName) as
//     the build before's entry (evidenceCheck), its App id included, and current's MergeWindow mark
//     while the run's id is current's, else the mark firstMark gives a run new to the record
//     (Store.mergeWindowRun), as applyCheckRun marks one; and current's entry of a name no run
//     holds that has no check-run id, which the evidence record cannot key and the build before
//     keeps as it is. An entry whose run has not concluded, or that the record projects in
//     progress, keeps as its concluded run the higher id of the run current carries and the highest
//     readable run of its name below it that concludes (Check.Concluded, concludedFor); an entry
//     that concluded keeps none;
//   - Ext's OtherRuns: for a name two or more Apps' runs share, each App's newest run of it other
//     than that one;
//   - each run value holds unresolved or guarded (hidden), in checks and in OtherRuns, in progress
//     with no conclusion, and a name's entry so too where heldPrimary holds it: while any App's
//     newest run of the name is hidden, or under the whole-read or in-series hold
//     (projectedCheck), so no settlement of either build passes the name;
//   - Ext's UnresolvedRuns: the id of each run checks or OtherRuns projects that value holds
//     unresolved or guarded, in order, with no conclusion of it;
//   - suites: each suite value holds a state of, as recordSuite writes it;
//   - statuses: each context's newest terminal status, and Ext's AllStatuses each context's newest
//     status in any state with its creator, each keeping current's ObservedAt while it is current's
//     status, else taking now;
//   - Ext's EvidenceSeq: value's sequence.
//
// A map with no entry is nil, as the build before writes a record with none.
func (value evidenceValue) pullFields(current State, now int64, firstMark func(name, appID string) bool) pullFields {
	var fields pullFields
	byName := map[string][]cievidence.CheckRun{}
	for _, run := range value.Record.CheckRuns {
		byName[run.Name] = append(byName[run.Name], run)
	}
	for name, runs := range byName {
		newest, _ := cievidence.NewestRunOfName(runs, name)
		byApp := map[int64]cievidence.CheckRun{}
		for _, run := range runs {
			if held, ok := byApp[run.AppID]; !ok || run.ID > held.ID {
				byApp[run.AppID] = run
			}
		}
		for _, run := range byApp {
			if value.hidden(run) {
				fields.ext.UnresolvedRuns = append(fields.ext.UnresolvedRuns, checkRunID(run.ID))
			}
		}
		masked := value.heldPrimary(name, runs, newest)
		check := projectedCheck(newest, masked)
		check.Concluded = value.concludedFor(current.Checks[name].Concluded, runs, newest, masked)
		if held, ok := current.Checks[name]; ok && held.CheckRunID == check.CheckRunID {
			check.MergeWindow = held.MergeWindow
		} else {
			check.MergeWindow = firstMark(name, check.AppID)
		}
		if fields.checks == nil {
			fields.checks = map[string]Check{}
		}
		fields.checks[name] = check
		for _, run := range byApp {
			if run.ID != newest.ID {
				fields.ext.OtherRuns = append(fields.ext.OtherRuns, projectedCheck(run, value.hidden(run)))
			}
		}
	}
	for name, check := range current.Checks {
		if _, ok := fields.checks[name]; !ok && check.CheckRunID == 0 {
			if fields.checks == nil {
				fields.checks = map[string]Check{}
			}
			fields.checks[name] = check
		}
	}
	slices.SortFunc(fields.ext.OtherRuns, compareChecks)
	slices.Sort(fields.ext.UnresolvedRuns)
	for id, suite := range value.Suites {
		if suite.Status == "" {
			continue
		}
		if fields.suites == nil {
			fields.suites = map[string]Suite{}
		}
		fields.suites[id] = suite.Suite
	}
	fields.statuses = statusEntries(value.TerminalStatuses, current.Statuses, now)
	if len(value.Record.Statuses) > 0 {
		fields.ext.AllStatuses = make(map[string]NewestStatus, len(value.Record.Statuses))
		for _, status := range value.Record.Statuses {
			kept, ok := current.Statuses[status.Context]
			if ext := derivedExt(current.Ext); ext != nil {
				var newest NewestStatus
				newest, ok = ext.AllStatuses[status.Context]
				kept = newest.Status
			}
			fields.ext.AllStatuses[status.Context] = NewestStatus{Status: statusEntry(status, kept, ok, now), CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID}
		}
	}
	fields.ext.EvidenceSeq = value.Seq
	return fields
}

// statusEntries is each status of statuses as a record's entry, keyed by context (statusEntry).
func statusEntries(statuses []cievidence.Status, held map[string]Status, now int64) map[string]Status {
	if len(statuses) == 0 {
		return nil
	}
	entries := make(map[string]Status, len(statuses))
	for _, status := range statuses {
		kept, ok := held[status.Context]
		entries[status.Context] = statusEntry(status, kept, ok, now)
	}
	return entries
}

// statusEntry is status as a record's entry: kept, the record's entry of its context where ok,
// with its ObservedAt, where kept is the same status, and one observed at now otherwise.
func statusEntry(status cievidence.Status, kept Status, ok bool, now int64) Status {
	entry := Status{Context: status.Context, State: string(status.State), CreatedAt: formatEvidenceTime(status.CreatedAt), URL: status.TargetURL, Description: status.Description}
	observed := kept.ObservedAt
	kept.ObservedAt = 0
	if ok && kept == entry {
		entry.ObservedAt = observed
		return entry
	}
	entry.ObservedAt = now
	return entry
}

// formatEvidenceTime is t as GitHub writes a time, "" for none.
func formatEvidenceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

// heldListing is the listing st keeps (State.Ext's Listing): for a record the build before wrote,
// which keeps none, the record itself, named by its mark's time, else its last event.
func heldListing(st State) *Listing {
	if ext := derivedExt(st.Ext); ext != nil {
		if ext.Listing == nil {
			return nil
		}
		listing := *ext.Listing
		return &listing
	}
	at := st.WebhookAt
	if at == 0 {
		at = st.LastEventAt
	}
	return &Listing{By: listedByRecord, At: at}
}

// settlementFrom is the write of a pull request's record from value, the head's evidence record
// (writeHead), keeping every field the build before's record holds and following its rules:
//
//   - A record derived from a newer evidence record (Ext's EvidenceSeq above value's) changes
//     nothing: a write that lost its race never takes a record back.
//   - A record holding what value lacks, or holds at an earlier state (accountsFor), which another
//     writer wrote since the bridge read it, changes nothing and sets stale, so writeHead bridges it
//     before it writes.
//   - Its checks, suites and statuses become value's (pullFields), its Ext too. Ordinary CI changes
//     re-arm the record, clear SettledHash and stamp LastEventAt. App-only check changes,
//     listing-only suite changes and status metadata changes re-arm nothing. A marked merge-window
//     run replacing no run or a marked window run re-arms only a settled record, keeping SettledHash:
//     the snapshot excludes it, so a waiting claim keeps its one request and an already-verified
//     snapshot needs no new request (resettles).
//   - On a record the build before wrote last, which holds no Ext, Ext and schema 2 come back with
//     no change of an entry: the write re-arms nothing and moves no generation (State.restored),
//     unless the build before last settled the record (marked, SettledEmitted) and this build's
//     groups of it differ from the build before's (buildBeforesGroupsDiffer): then it re-arms the
//     record and clears SettledHash, so the next claim takes the next generation and publishes this
//     build's settlement of the same check-run ids, which every reader takes as newer (D13). The
//     quiet period does not start again, since no evidence changed. That holds where value was
//     active evidence before the write; where it was none, the bridge guarded every run of the
//     record (Option X, bridgeRecord), which projects each in progress, a change of an entry that
//     re-arms the record once.
//
// The listing a write names the pull request by (listing, nil for none) replaces the record's own
// where it comes from another source, or where the record is written anyway. Only the listener
// first-marks window runs (Store.mergeWindowRun); no claim ID or settled hash is made here.
// The publishing mark of the record's generation and snapshot (RecordExt.Publishing) is
// kept while the write re-arms nothing, whether or not a claim stands, and dropped by a re-arm,
// which moves the generation it marked (rearm); a record whose Ext holds the mark alone is one the
// build before wrote last (derivedExt). A record that holds nothing, of a head value holds nothing
// of, is not made.
func (s *Store) settlementFrom(value evidenceValue, listing *Listing, stale *bool) func(*State) bool {
	return func(st *State) bool {
		held := derivedExt(st.Ext)
		if held != nil && held.EvidenceSeq > value.Seq {
			return false
		}
		if !value.accountsFor(*st) {
			*stale = true
			return false
		}
		now := s.clock.Now().UnixMilli()
		next := value.pullFields(*st, now, s.mergeWindowRun)
		if len(next.checks) == 0 && len(next.suites) == 0 && len(next.statuses) == 0 && len(next.ext.AllStatuses) == 0 &&
			held == nil && len(st.Checks) == 0 && len(st.Suites) == 0 && len(st.Statuses) == 0 {
			return false
		}
		next.ext.Listing = heldListing(*st)
		if listing != nil && (next.ext.Listing == nil || next.ext.Listing.By != listing.By) {
			next.ext.Listing = listing
		}
		checksRearm, checksWindow, checksWrite := diffChecks(st.Checks, next.checks)
		suitesRearm, suitesWrite := diffSuites(st.Suites, next.suites)
		statusesRearm, statusesWrite := diffStatuses(st.Statuses, next.statuses)
		extRearm, extWrite := diffExt(held, next.ext)
		rearms := checksRearm || suitesRearm || statusesRearm || extRearm
		if !rearms && !checksWindow && !checksWrite && !suitesWrite && !statusesWrite && !extWrite {
			return false
		}
		if listing != nil {
			next.ext.Listing = listing
		}
		restoring := held == nil
		published := *st
		st.Checks, st.Suites, st.Statuses = next.checks, next.suites, next.statuses
		ext := next.ext
		if published.Ext != nil && published.Ext.Publishing != nil && published.markStands(published.Hash()) {
			ext.Publishing = published.Ext.Publishing
		}
		st.Ext = &ext
		if rearms && restoring && regainsOnlyDropped(published, *st) {
			rearms = false
		}
		switch {
		case rearms:
			rearm(st)
			st.SettledHash = ""
			st.LastEventAt = now
			st.Ext.Publishing = nil
			st.restored = false
		case restoring && published.SettledEmitted && buildBeforesGroupsDiffer(published, *st):
			rearm(st)
			st.SettledHash = ""
			st.Ext.Publishing = nil
			st.restored = false
		default:
			if checksWindow {
				if st.SettledEmitted {
					rearm(st)
					st.Ext.Publishing = nil
				}
				st.LastEventAt = now
			}
			if restoring {
				st.restored = true
			}
		}
		return true
	}
}

// diffChecks distinguishes window-only changes because they do not invalidate a waiting claim's
// verified CI snapshot. An App-only restoration must not restart the quiet period either;
// a Concluded change still differs after that App is removed, as it does in applyCheckRun.
func diffChecks(current, next map[string]Check) (rearms, window, writes bool) {
	for name, check := range next {
		held, ok := current[name]
		switch {
		case ok && held == check:
		case ok && sameBesidesApp(held, check):
			writes = true
		case check.MergeWindow && (!ok || held.MergeWindow):
			window = true
		default:
			rearms = true
		}
	}
	for name := range current {
		if _, ok := next[name]; !ok {
			rearms = true
		}
	}
	return rearms, window, writes
}

func sameBesidesApp(a, b Check) bool {
	a.AppID = b.AppID
	return a == b
}

// diffSuites is how next's suites differ from current's: rearms where a suite is made, gone or
// changed in more than its listing (NoPullRequest), as recordSuite re-arms; writes where only its
// listing changed.
func diffSuites(current, next map[string]Suite) (rearms, writes bool) {
	for id, suite := range next {
		held, ok := current[id]
		switch {
		case !ok:
			rearms = true
		case held == suite:
		default:
			relisted := held
			relisted.NoPullRequest = suite.NoPullRequest
			if relisted == suite {
				writes = true
			} else {
				rearms = true
			}
		}
	}
	for id := range current {
		if _, ok := next[id]; !ok {
			rearms = true
		}
	}
	return rearms, writes
}

// diffStatuses is how next's statuses differ from current's: rearms where a context is made, gone
// or in another state, as recordStatus re-arms; writes where only its time, link or description
// changed.
func diffStatuses(current, next map[string]Status) (rearms, writes bool) {
	for name, status := range next {
		held, ok := current[name]
		switch {
		case !ok:
			rearms = true
		case held == status:
		case held.State != status.State:
			rearms = true
		default:
			writes = true
		}
	}
	for name := range current {
		if _, ok := next[name]; !ok {
			rearms = true
		}
	}
	return rearms, writes
}

// diffExt is how next differs from current, a record's Ext: on a record without one (the build
// before wrote it last) next is written back and re-arms nothing (settlementFrom); otherwise a
// change of the snapshot's own entries (an OtherRuns entry's id, status or conclusion, a context
// whose newest status is not terminal and its state) re-arms, and any other change, the marker
// (UnresolvedRuns) among them, is written.
func diffExt(current *RecordExt, next RecordExt) (rearms, writes bool) {
	if current == nil {
		return false, true
	}
	if !slices.EqualFunc(current.OtherRuns, next.OtherRuns, func(a, b Check) bool {
		return a.Name == b.Name && a.CheckRunID == b.CheckRunID && a.Status == b.Status && a.Conclusion == b.Conclusion
	}) || !maps.Equal(newestUnfinished(current.AllStatuses), newestUnfinished(next.AllStatuses)) {
		return true, true
	}
	writes = !slices.Equal(current.OtherRuns, next.OtherRuns) || !maps.Equal(current.AllStatuses, next.AllStatuses) ||
		!slices.Equal(current.UnresolvedRuns, next.UnresolvedRuns) || current.EvidenceSeq != next.EvidenceSeq ||
		!equalListings(current.Listing, next.Listing)
	return false, writes
}

// newestUnfinished is the state of each context of all whose newest status is not terminal, which
// the snapshot takes (State.snapshot).
func newestUnfinished(all map[string]NewestStatus) map[string]string {
	states := map[string]string{}
	for name, status := range all {
		if !contracts.TerminalStatusState(status.State) {
			states[name] = status.State
		}
	}
	return states
}

func equalListings(a, b *Listing) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
