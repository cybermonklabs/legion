//go:build natslive

package calls

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay/waya"
)

const (
	byReadService = "the read service"
	byFanout      = "fan-out"
	byRig         = "the rig"
)

var wayACarriers = map[string][]string{
	byReadService: {"follow", "loseP", "rehash", "rewrite"},
	byFanout: {
		"barrier", "check", "dropTaken", "followTail", "handle", "missingRowGap", "pause", "push", "readIds", "readList", "reconnectAt",
		"resend", "resolve", "resume", "rowLandsNoNumber", "storeApply", "storeRest", "take", "takeover", "writeKeys", "writeM", "writePlace", "writeRow",
	},
	byRig: {
		"ageLog", "bucketLoss", "catchUp", "close", "damage", "expire", "expireCopy", "fill", "leaderLag", "logCut", "logRestore", "loseIndex",
		"loseStart", "mboxRestore", "publish", "readable", "repair", "room", "rowBack", "takeBackup", "tick", "unreadable",
	},
	"nobody: the service does not answer the call mail": {
		"hbAnswer", "hbStop", "qConnectAt", "qDeliver", "qForward", "qJudge", "qPause", "qRead", "qResume", "qSend", "sessRead",
	},
	"nobody: the one step of the model is several calls of a program": {"heartbeat", "signIn"},
	"nobody: only a planted fault of the model takes it":              {"noteBid"},
}

var (
	wayASessions = map[string]string{"s1": "ses_a", "s2": "ses_b"}
	wayATopics   = map[string]string{"A": ownTopic, "B": publicTopic}
)

type wayAArm struct {
	name    string
	world   *wayAWorld
	carries map[string]func(waya.Step) error
}

func (a *wayAArm) Name() string { return a.name }

func (a *wayAArm) Actions() []string { return slices.Sorted(maps.Keys(a.carries)) }

func (a *wayAArm) Carry(_ context.Context, step waya.Step) error {
	if err := a.carries[step.Action](step); err != nil {
		return err
	}
	return a.world.holds(step.After, a.world.replicas[(step.Index+1)%2])
}

type wayACall struct {
	by      *replica
	session string
	before  native.CanonicalScope
	scope   native.CanonicalScope
	request native.SessionListRequest
}

func (c wayACall) answer() (native.SessionListResult, error) {
	r := c.by.rig
	return c.by.calls.List(r.context(), c.by.conn, callerOf(r.t, c.session, c.scope), c.request, noPresence)
}

type wayAWorld struct {
	*rig
	replicas [2]*replica
	saved    map[string]native.SessionListBase
	send     func(wayACall) (native.SessionListResult, error)
}

func wayAWorldAt(r *rig, start waya.State) *wayAWorld {
	r.t.Helper()
	r.listsPrivate()
	w := &wayAWorld{
		rig: r, replicas: [2]*replica{r.replica, r.startReplica(r.cluster.URLs()[1])},
		saved: map[string]native.SessionListBase{}, send: wayACall.answer,
	}
	for number := start.Log.First; number <= start.Log.Last; number++ {
		require.NoError(r.t, w.firstList(start.Log.Entries[number]), "entry %d of the start", number)
	}
	require.NoError(r.t, w.holds(start, w.replicas[1]), "the start")
	return w
}

func (w *wayAWorld) arms() []waya.Arm {
	change := func(start bool) func(waya.Step) error {
		return func(step waya.Step) error { return w.change(step, start) }
	}
	return []waya.Arm{
		&wayAArm{name: byReadService, world: w, carries: map[string]func(waya.Step) error{
			"follow": change(false), "rehash": change(true), "loseP": change(true), "rewrite": w.renew,
		}},
		&wayAArm{name: byRig, world: w, carries: map[string]func(waya.Step) error{
			"allow": func(waya.Step) error { return nil }, "publish": w.publish, "tick": w.tick, "ageLog": w.ageLog, "close": w.close,
		}},
	}
}

func (w *wayAWorld) firstList(entry waya.Entry) error {
	if entry.Kind != "list" || entry.RestsOn != 0 {
		return fmt.Errorf("%+v is not a first list", entry)
	}
	call := wayACall{by: w.replicas[0], session: wayASessions[entry.Session], scope: wayAScope(entry.Generation, entry.Sees), request: startOn(nil)}
	none, err := call.answer()
	if err != nil {
		return err
	}
	if none.Status != native.SessionListStatusNoList {
		return fmt.Errorf("the service answered %s with the list %+v before the first list of %s", none.Status, none.List, call.session)
	}
	call.request = wholeAfter(none, nil, topicsOf(entry)...)
	call.request.NewSession = true
	got, err := call.answer()
	if err != nil {
		return err
	}
	return w.takes(entry, got)
}

func (w *wayAWorld) change(step waya.Step, start bool) error {
	entry := written(step)
	session := wayASessions[entry.Session]
	base, saved := w.saved[session]
	if !saved {
		return fmt.Errorf("%s has no list to change", session)
	}
	request := native.SessionListRequest{Base: &base}
	if start {
		request = startOn(&base)
	}
	_, before := newestWayAList(step.Before.Log, entry.Session)
	request.Add, request.Remove = without(topicsOf(entry), topicsOf(before)), without(topicsOf(before), topicsOf(entry))
	rights := step.Before.Sessions[entry.Session]
	got, err := w.send(wayACall{
		by: w.replicas[step.Index%2], session: session, request: request,
		before: wayAScope(rights.Generation, rights.Sees), scope: wayAScope(entry.Generation, entry.Sees),
	})
	if err != nil {
		return err
	}
	return w.takes(entry, got)
}

func (w *wayAWorld) takes(entry waya.Entry, got native.SessionListResult) error {
	if got.Status != native.SessionListStatusStored || got.Gap != nil || len(got.Refused) != 0 || got.Later != nil ||
		got.List.ListSeq != uint64(entry.FirstSeq) || !slices.Equal(sorted(got.List.Topics), topicsOf(entry)) {
		return fmt.Errorf("the call answered %+v with the list %+v, and the model stores %+v", got, got.List, entry)
	}
	w.saved[wayASessions[entry.Session]] = got.List.SessionListBase
	return nil
}

func (w *wayAWorld) renew(step waya.Step) error {
	w.advance(7 * time.Hour)
	w.replicas[step.Index%2].renews(wayASessions[written(step).Session])
	return nil
}

func (w *wayAWorld) publish(step waya.Step) error {
	w.put(strings.TrimSuffix(wayATopics[written(step).Topic], ">")+"created", []byte("{}"))
	return nil
}

func (w *wayAWorld) tick(step waya.Step) error {
	w.advance(time.Duration(step.After.Env.Now-step.Before.Env.Now) * 5 * time.Second)
	return nil
}

func (w *wayAWorld) ageLog(step waya.Step) error {
	return w.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: uint64(step.After.Log.First)})
}

func (w *wayAWorld) close(waya.Step) error {
	w.listsPrivate("ALPHA")
	return nil
}

type wayAHeld struct {
	Number, First, RestsOn uint64
	FirstWrite             string
	Topics                 []string
	ContextID, Rights      string
}

func (w *wayAWorld) held(session string, number, first uint64, firstWrite string, list listentry.List) wayAHeld {
	w.t.Helper()
	var scope native.CanonicalScope
	require.NoError(w.t, json.Unmarshal(list.Scope, &scope))
	return wayAHeld{
		Number: number, First: first, RestsOn: valueOf(list.RestsOn), FirstWrite: firstWrite, Topics: sorted(list.Topics),
		ContextID: list.ContextID, Rights: callerOf(w.t, session, scope).ContextID,
	}
}

type wayARecord struct {
	Stands, NamesFanout, Gap bool
	ContextID                string
	Place                    uint64
}

func (w *wayAWorld) holds(state waya.State, asked *replica) error {
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		return err
	}
	if first, last := info.State.FirstSeq, info.State.LastSeq; first != uint64(state.Log.First) || last != uint64(state.Log.Last) {
		return fmt.Errorf("the log holds %d to %d, and the model's %d to %d", first, last, state.Log.First, state.Log.Last)
	}
	for _, name := range slices.Sorted(maps.Keys(state.Sessions)) {
		if err := w.holdsList(state, name, asked); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if last := w.lastNumber(); last != uint64(state.Log.Last) {
		return fmt.Errorf("the questions about the lists brought the log from %d to %d", state.Log.Last, last)
	}
	return nil
}

func (w *wayAWorld) holdsList(state waya.State, name string, asked *replica) error {
	number, entry := newestWayAList(state.Log, name)
	if number == 0 {
		return errors.New("the model has no list here, and this arm has no answer to compare with that")
	}
	session, scope := wayASessions[name], wayAScope(entry.Generation, entry.Sees)
	id, base := callerOf(w.t, session, scope).ContextID, w.saved[session]
	want := wayAHeld{
		Number: uint64(number), First: uint64(entry.FirstSeq), RestsOn: uint64(entry.RestsOn), FirstWrite: base.Write, Topics: topicsOf(entry),
		ContextID: id, Rights: id,
	}

	seq, logged := w.entry(session)
	if got := w.held(session, seq, cmp.Or(valueOf(logged.List.FirstSeq), seq), cmp.Or(logged.List.FirstWrite, logged.Write), logged.List); !reflect.DeepEqual(got, want) {
		return fmt.Errorf("the log holds %+v, and the model %+v", got, want)
	}

	copied := w.copy(session)
	if copied.Newest == nil || copied.Writing != nil || copied.LogID != logIdentity {
		return fmt.Errorf("the copy for the log %s lacks a list (%t) or has one under way (%t)", copied.LogID, copied.Newest == nil, copied.Writing != nil)
	}
	if copied.Newest.Write != logged.Write {
		return fmt.Errorf("the copy holds the write %s, and the log %s", copied.Newest.Write, logged.Write)
	}
	list, err := listentry.DecodeList(copied.Newest.List)
	if err != nil {
		return err
	}
	if got := w.held(session, copied.Newest.Seq, copied.Newest.FirstSeq, copied.Newest.FirstWrite, list); !reflect.DeepEqual(got, want) {
		return fmt.Errorf("the copy holds %+v, and the model %+v", got, want)
	}

	recordAt, record, err := w.store.ReadSession(testnats.Context(w.t), session)
	if err != nil {
		return err
	}
	gaps, err := stores.DecodeGaps(record.Gaps)
	if err != nil {
		return err
	}
	rights, reader := state.Sessions[name], state.Reader
	wantRecord := wayARecord{
		Stands: reader.BucketID[name] != 0, NamesFanout: reader.BucketID[name] == state.Bucket.ID,
		Gap:       reader.OpenGap[name] != 0 || reader.OpenTimeGap[name] >= 0,
		ContextID: callerOf(w.t, session, wayAScope(rights.Generation, rights.Sees)).ContextID, Place: uint64(rights.ReadPlace),
	}
	if got := (wayARecord{
		Stands: recordAt.Value.Data != nil, NamesFanout: record.FanoutID == fanoutID, Gap: len(gaps) != 0,
		ContextID: record.ContextID, Place: record.Place.Seq,
	}); got != wantRecord {
		return fmt.Errorf("the session's record holds %+v with the gaps %s, and the model %+v", got, record.Gaps, wantRecord)
	}

	got, err := wayACall{by: asked, session: session, scope: scope, request: startOn(nil)}.answer()
	if err != nil {
		return fmt.Errorf("the other replica: %w", err)
	}
	if got.Status != native.SessionListStatusChanged || got.Gap != nil || got.ContextID != id ||
		got.List.SessionListBase != base || !slices.Equal(sorted(got.List.Topics), want.Topics) {
		return fmt.Errorf("the other replica answered %+v with the list %+v, and the model holds %+v", got, got.List, want)
	}
	return nil
}

func (w *wayAWorld) racesAnOlderCopy() {
	w.t.Helper()
	older := w.startReplica(w.cluster.URLs()[1])
	w.send = func(call wayACall) (native.SessionListResult, error) {
		request := startOn(call.request.Base)
		request.Remove = []string{publicTopic}
		var got native.SessionListResult
		late, err := older.calls.List(w.context(), older.conn, callerOf(w.t, call.session, call.before), request, func(context.Context) (err error) {
			got, err = call.answer()
			return err
		})
		if err != nil {
			return got, fmt.Errorf("the change on the older copy: %w", err)
		}
		return got, call.showsTheSame(late, got, call.before)
	}
}

func (w *wayAWorld) losesTheLogsAnswer() {
	w.t.Helper()
	hold := testnats.StartReplyHold(w.t, w.cluster.URLs()[0])
	deaf := w.startReplica(hold.URL())
	w.send = func(call wayACall) (native.SessionListResult, error) {
		held := hold.Hold(native.SessionListPrefix + call.session)
		call.by = deaf
		got, err := call.answer()
		select {
		case <-held.Withheld():
		default:
			err = errors.Join(err, errors.New("the log's answer was not withheld"))
		}
		hold.Release()
		if err != nil {
			return got, err
		}
		call.by = w.replicas[1]
		again, err := call.answer()
		if err != nil {
			return got, fmt.Errorf("the same change once more: %w", err)
		}
		return got, call.showsTheSame(again, got, call.scope)
	}
}

func (c wayACall) showsTheSame(later, stored native.SessionListResult, asked native.CanonicalScope) error {
	id := callerOf(c.by.rig.t, c.session, c.scope).ContextID
	var lacks *native.SessionListLacks
	if projects := without(asked.Projects, c.scope.Projects); len(projects) != 0 {
		lacks = &native.SessionListLacks{Projects: projects}
	}
	if later.Status != native.SessionListStatusChanged || stored.List == nil ||
		later.List.SessionListBase != stored.List.SessionListBase || !slices.Equal(later.List.Topics, stored.List.Topics) {
		return fmt.Errorf("the later change answered %s with the list %+v, and the earlier one %s with %+v", later.Status, later.List, stored.Status, stored.List)
	}
	if later.ContextID != id || !reflect.DeepEqual(later.Lacks, lacks) || later.Gap != nil {
		return fmt.Errorf("the later change answered the rights %s, what they lack %+v and the gap %+v, and the model has %s, %+v and no gap",
			later.ContextID, later.Lacks, later.Gap, id, lacks)
	}
	return nil
}

func written(step waya.Step) waya.Entry { return step.After.Log.Entries[step.After.Log.Last] }

func newestWayAList(log waya.Log, session string) (int, waya.Entry) {
	for number := log.Last; number >= log.First; number-- {
		if entry := log.Entries[number]; entry.Kind == "list" && entry.Session == session {
			return number, entry
		}
	}
	return 0, waya.Entry{}
}

func wayAScope(generation int, sees []string) native.CanonicalScope {
	scope := fullScope
	scope.BindingGeneration = uint64(generation)
	if !slices.Contains(sees, "P") {
		scope.Projects = nil
	}
	return scope
}

func topicsOf(entry waya.Entry) []string {
	topics := make([]string, len(entry.Topics))
	for i, topic := range entry.Topics {
		topics[i] = wayATopics[topic]
	}
	return sorted(topics)
}

func sorted(topics []string) []string { return slices.Sorted(slices.Values(topics)) }

func without(values, others []string) []string {
	return slices.DeleteFunc(slices.Clone(values), func(value string) bool { return slices.Contains(others, value) })
}
