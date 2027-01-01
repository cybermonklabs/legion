package consumernames

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	foundNoneLogical = "ses-1"
	foundNoneFixed   = "session"
	foundNoneChanges = 2
	foundNoneWorlds  = 20_000
)

var (
	errWalkFault   = errors.New("the request failed")
	errWalkStopped = errors.New("the other process stopped")
)

type walkChoices struct {
	taken, of        []int
	at, made, replay int
}

func (c *walkChoices) choose(of int) int {
	if c.at == len(c.taken) {
		c.taken, c.of = append(c.taken, 0), append(c.of, of)
	}
	c.at++
	taken := c.taken[c.at-1]
	if taken > 0 {
		c.made++
	}
	return taken
}

func (c *walkChoices) next(changes int) bool {
	c.at, c.made = 0, 0
	for i := len(c.taken) - 1; i >= 0; i-- {
		c.taken[i]++
		c.taken, c.of = c.taken[:i+1], c.of[:i+1]
		made := 0
		for _, taken := range c.taken {
			if taken > 0 {
				made++
			}
		}
		if c.taken[i] < c.of[i] && made <= changes {
			c.replay = len(c.taken)
			return true
		}
		c.taken, c.of = c.taken[:i], c.of[:i]
	}
	return false
}

type foundNoneSearch struct {
	worlds  map[uint64]struct{}
	none    map[uint64]bool
	never   map[uint64]bool
	said    map[uint64][]string
	silent  map[uint64][]string
	untold  map[string][][]string
	runs    int
	changes int
}

type foundNoneWalk struct {
	*harness
	t       *testing.T
	s       *foundNoneSearch
	choices *walkChoices
	now     time.Time
	order   []string
	seen    uint64
	ids     map[string]int
	writes  map[uint64]int
	said    bool
	deletes bool
	looks   bool
	current string
	last    string
	read    string
	told    string
	merged  bool
	deleted bool
	truly   bool
	surely  bool
	blind   bool
}

func hashed(before uint64, text []byte) uint64 {
	sum := fnv.New64a()
	_, _ = sum.Write(binary.BigEndian.AppendUint64(nil, before))
	_, _ = sum.Write(text)
	return sum.Sum64()
}

var foundNoneState = sync.OnceValues(func() (StoreState, error) { return newMemStore().State(context.Background()) })

func (h *harness) copied() *harness {
	return &harness{
		store:  &memStore{sentinel: h.store.sentinel, sentinelRevision: h.store.sentinelRevision, records: maps.Clone(h.store.records), deleted: maps.Clone(h.store.deleted), seq: h.store.seq},
		server: &fakeServer{consumers: maps.Clone(h.server.consumers), capacity: h.server.capacity, lastSeq: h.server.lastSeq},
	}
}

func nameIn(ids map[string]int, name string) int {
	if name == "" || name == foundNoneFixed {
		return -len(name)
	}
	id, known := ids[name]
	if !known {
		id = len(ids) + 1
		ids[name] = id
	}
	return id
}

func numbered(text []byte, word string, numbers ...int) []byte {
	text = append(append(text, ' '), word...)
	for _, number := range numbers {
		text = strconv.AppendInt(append(text, ' '), int64(number), 10)
	}
	return text
}

func flag(set bool) int {
	if set {
		return 1
	}
	return 0
}

func recordText(ids map[string]int, record Record) []byte {
	text := numbered(make([]byte, 0, 256), "current", nameIn(ids, record.Current), int(record.Start))
	if op := record.Op; op != nil {
		text = numbered(numbered(numbered(text, string(op.Kind)), op.Owner), string(op.Native), nameIn(ids, op.Old), nameIn(ids, op.Candidate), flag(op.StartPending), flag(op.FloorRecorded))
	}
	if record.LastFloor != nil {
		text = numbered(text, "floor", nameIn(ids, record.LastFloor.Name), int(record.LastFloor.Floor))
	}
	for _, name := range record.Retired {
		text = numbered(text, "retired", nameIn(ids, name))
	}
	for _, abandoned := range record.Abandoned {
		text = numbered(text, "abandoned", nameIn(ids, abandoned.Name))
	}
	return text
}

func (w *foundNoneWalk) world() uint64 {
	ids := maps.Clone(w.ids)
	stored := w.store.records[foundNoneLogical]
	write, known := w.writes[stored.revision]
	text := numbered(recordText(ids, stored.record), "at", write, flag(known), w.choices.made, flag(w.said), flag(w.deleted), flag(w.truly), flag(w.surely))
	if op := stored.record.Op; op != nil {
		text = numbered(text, "ago", int(min(w.now.Sub(op.ReservedAt), testSettleAge)))
	}
	unnamed := 0
	held := make([]int, len(ids)+1)
	for name := range w.server.consumers {
		if id, named := ids[name]; named {
			held[id] = 1
		} else {
			unnamed++
		}
	}
	return hashed(w.seen, numbered(numbered(text, "held", held...), "fixed", flag(w.server.holds(foundNoneFixed)), unnamed))
}

func (w *foundNoneWalk) config(owner string, store Store, server Server) Config {
	cfg := w.names(owner).cfg
	cfg.Store, cfg.Server, cfg.Poll = store, server, time.Nanosecond
	cfg.Now = func() time.Time { return w.now }
	cfg.CreateBound = 24 * time.Hour
	return cfg
}

func (w *foundNoneWalk) none() bool {
	record := w.store.records[foundNoneLogical].record
	if record.Current != "" && w.server.holds(record.Current) {
		return false
	}
	switch op := record.Op; {
	case op == nil:
		return true
	case op.Kind == OpReplace:
		return op.Candidate == record.Current
	case op.Kind == OpCreate:
		return !w.server.holds(op.Candidate)
	}
	return true
}

type other struct {
	*foundNoneWalk
	stopsAfter, changes int
}

func (o *other) stopped() bool { return o.stopsAfter > 0 && o.changes >= o.stopsAfter }

func (o *other) changed(err error) error {
	if o.changes++; o.stopped() {
		return errWalkStopped
	}
	return err
}

func (o *other) State(context.Context) (StoreState, error) { return foundNoneState() }

func (o *other) Read(ctx context.Context, logical string) (Record, uint64, error) {
	o.now = o.now.Add(time.Second)
	if o.stopped() {
		return Record{}, 0, errWalkStopped
	}
	return o.store.Read(ctx, logical)
}

func (o *other) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	if o.stopped() {
		return 0, errWalkStopped
	}
	written, err := o.store.Write(ctx, logical, record, revision)
	return written, o.changed(err)
}

func (o *other) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if o.stopped() {
		return nil, errWalkStopped
	}
	return o.server.Info(ctx, name)
}

func (o *other) Delete(ctx context.Context, name string) (bool, error) {
	if o.stopped() {
		return false, errWalkStopped
	}
	held, err := o.server.Delete(ctx, name)
	return held, o.changed(err)
}

func (o *other) create(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
	if o.stopped() {
		return nil, errWalkStopped
	}
	info, err := o.server.create(foundNoneLogical)(ctx, name, start)
	return info, o.changed(err)
}

type otherAct struct {
	name string
	do   func(*foundNoneWalk) (happens bool)
}

func otherCalls(name string, changes int, call func(ctx context.Context, n *Names, create CreateFunc) error) (acts []otherAct) {
	for stopsAfter := range changes + 1 {
		act := otherAct{name: "the other process " + name}
		if stopsAfter > 0 {
			act.name += fmt.Sprintf(", and stops after change %d", stopsAfter)
		}
		act.do = func(w *foundNoneWalk) bool {
			o := &other{foundNoneWalk: w, stopsAfter: stopsAfter}
			now := w.now
			err := call(context.Background(), New(w.config("p2", o, o)), o.create)
			w.now = now
			if err != nil && !o.stopped() && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrConsumerLimit) && !errors.Is(err, ErrNoSafeStart) {
				w.t.Fatalf("after %v the other process %s answered %v", w.order, act.name, err)
			}
			return stopsAfter == 0 || o.stopped()
		}
		acts = append(acts, act)
	}
	return acts
}

func otherEnsures(ctx context.Context, n *Names, create CreateFunc) error {
	_, _, err := n.Ensure(ctx, foundNoneLogical, CreateRequest{Create: create, First: first(7)})
	return err
}

func otherReplaces(ctx context.Context, n *Names, create CreateFunc) error {
	sel, err := n.SelectExisting(ctx, foundNoneLogical, create)
	if err != nil || sel.Missing || sel.Record.Current == "" || sel.Created {
		return err
	}
	_, err = n.Replace(ctx, sel, 9, create)
	return err
}

func otherDeletes(ctx context.Context, n *Names, _ CreateFunc) error {
	_, err := n.Delete(ctx, foundNoneLogical, nil)
	return err
}

func inTurn(first, then func(context.Context, *Names, CreateFunc) error) func(context.Context, *Names, CreateFunc) error {
	return func(ctx context.Context, n *Names, create CreateFunc) error {
		if err := first(ctx, n, create); err != nil {
			return err
		}
		return then(ctx, n, create)
	}
}

var otherActs = slices.Concat(
	[]otherAct{
		{"nothing", func(*foundNoneWalk) bool { return true }},
		{"the consumer vanishes", func(w *foundNoneWalk) bool {
			current := w.store.records[foundNoneLogical].record.Current
			held := w.server.holds(current)
			delete(w.server.consumers, current)
			return held
		}},
	},
	otherCalls("ensures", 5, otherEnsures),
	otherCalls("replaces", 5, otherReplaces),
	otherCalls("deletes", 3, otherDeletes),
	otherCalls("ensures, and then replaces", 0, inTurn(otherEnsures, otherReplaces)),
	otherCalls("deletes, and then ensures", 0, inTurn(otherDeletes, otherEnsures)),
	otherCalls("gives an open operation up", 0, func(ctx context.Context, n *Names, _ CreateFunc) error {
		sel, err := n.Resolve(ctx, foundNoneLogical)
		if err == nil && sel.Record.Op != nil {
			_, err = n.abandon(ctx, sel)
		}
		return err
	}),
)

func (w *foundNoneWalk) acts(name string) {
	if name == fixedReplaced {
		if _, err := w.server.create(foundNoneLogical)(context.Background(), foundNoneFixed, Start{Seq: 7}); err != nil {
			w.t.Fatal(err)
		}
		w.store.put(foundNoneLogical, Record{Key: foundNoneLogical, Start: 7, Op: &Op{Kind: OpReplace, Owner: "converter", Old: foundNoneFixed, Candidate: FreshName(foundNoneFixed), ReservedAt: w.now}})
	} else {
		at := slices.IndexFunc(otherActs, func(act otherAct) bool { return act.name == name })
		if at < 0 || !otherActs[at].do(w) {
			w.t.Fatalf("after %v this cannot happen: %s", w.order, name)
		}
	}
	w.order = append(w.order, name)
}

type caller struct{ *foundNoneWalk }

func (c caller) request(name string, writes bool) (made, answered bool) {
	if c.merged {
		return false, false
	}
	for {
		act := otherActs[c.choices.choose(len(otherActs))]
		if act.name == "nothing" {
			break
		}
		c.order = append(c.order, act.name)
		if !act.do(c.foundNoneWalk) {
			c.merged = true
			return false, false
		}
	}
	c.reads()
	if c.choices.at > c.choices.replay {
		world := c.world()
		if _, known := c.s.worlds[world]; known {
			c.merged = true
			return false, false
		}
		c.s.worlds[world] = struct{}{}
	}
	ends := []string{"", "fails", "loses its answer"}
	if !writes {
		ends = ends[:2]
	}
	end := ends[c.choices.choose(len(ends))]
	c.order = append(c.order, strings.TrimSpace("the call's "+name+" "+end))
	if end != "" {
		c.observes([]byte(name + " failed"))
	}
	return end != "fails", end == ""
}

func (w *foundNoneWalk) write(revision uint64) int {
	if _, known := w.writes[revision]; !known {
		w.writes[revision] = len(w.writes)
	}
	return w.writes[revision]
}

func (w *foundNoneWalk) reads() {
	none := w.none()
	w.truly = w.truly || none
	w.surely = w.surely || none && !w.deleted
}

func (w *foundNoneWalk) observes(text []byte) {
	if w.seen = hashed(w.seen, text); w.truly {
		w.s.none[w.seen] = true
	}
}

func (w *foundNoneWalk) holds(record Record) {
	op := record.Op
	w.current, w.looks = record.Current, op == nil || op.Old != record.Current || w.deletes && op.Kind == OpDelete
}

func (w *foundNoneWalk) owes() {
	if w.looks && w.last == w.current && w.last != w.told && w.last != w.read {
		w.requireTold("read another consumer")
		w.read = w.last
	}
}

func (w *foundNoneWalk) finds(info *jetstream.ConsumerInfo) {
	if !w.looks && !w.merged {
		w.untold("the call told of a consumer that an open operation takes away")
	}
	if w.told = info.Name; w.read == info.Name {
		w.read = ""
	}
}

func (w *foundNoneWalk) untold(wrong string) {
	w.s.untold[wrong] = append(w.s.untold[wrong], slices.Clone(w.order))
}

func (w *foundNoneWalk) requireTold(then string) {
	if w.read != "" && !w.merged {
		w.untold("the call read the session's consumer and " + then + " before it told so")
	}
	w.read = ""
}

func (w *foundNoneWalk) says() {
	if w.merged {
		return
	}
	w.requireTold("said that there is none")
	w.told = ""
	w.said = true
	if _, known := w.s.said[w.seen]; !known {
		w.s.said[w.seen] = slices.Clone(w.order)
	}
}

func kindOf(err error) string {
	for _, kind := range []error{ErrNoRecord, ErrRecordDeleted, ErrConflict, ErrNotFound, ErrConsumerLimit} {
		if errors.Is(err, kind) {
			return kind.Error()
		}
	}
	return fmt.Sprint(err)
}

func (c caller) State(context.Context) (StoreState, error) { return foundNoneState() }

func (c caller) Read(ctx context.Context, logical string) (Record, uint64, error) {
	c.now = c.now.Add(time.Second)
	if _, answered := c.request("read of the record", false); !answered {
		c.blind = true
		return Record{}, 0, errWalkFault
	}
	record, revision, err := c.store.Read(ctx, logical)
	c.holds(record)
	c.last = ""
	c.observes(numbered(numbered(recordText(c.ids, record), "read at", c.write(revision)), kindOf(err)))
	return record, revision, err
}

func (c caller) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	made, answered := c.request("write of the record", true)
	if !made {
		return 0, errWalkFault
	}
	written, err := c.store.Write(ctx, logical, record, revision)
	c.truly = c.truly || c.none()
	if !answered {
		return 0, errWalkFault
	}
	if err == nil {
		c.holds(record)
		c.owes()
	}
	c.observes(numbered(numbered(recordText(c.ids, record), "written at", c.write(written)), kindOf(err)))
	return written, err
}

func (c caller) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if _, answered := c.request("read of a consumer", false); !answered {
		return nil, errWalkFault
	}
	info, err := c.server.Info(ctx, name)
	if err == nil {
		c.last = name
		c.owes()
	}
	c.observes(numbered(numbered(nil, "consumer", nameIn(c.ids, name)), kindOf(err)))
	return info, err
}

func (c caller) Delete(ctx context.Context, name string) (bool, error) {
	made, answered := c.request("delete", true)
	if !made {
		return false, errWalkFault
	}
	deleted, err := c.server.Delete(ctx, name)
	c.deleted = true
	c.reads()
	if !answered {
		return false, errWalkFault
	}
	c.observes(numbered(numbered(nil, "deleted", nameIn(c.ids, name), flag(deleted)), kindOf(err)))
	return deleted, err
}

func (c caller) create(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
	made, answered := c.request("create", true)
	if !made {
		return nil, errWalkFault
	}
	info, err := c.server.create(foundNoneLogical)(ctx, name, start)
	if !answered {
		return nil, errWalkFault
	}
	c.observes(numbered(numbered(nil, "created", nameIn(c.ids, name)), kindOf(err)))
	return info, err
}

func (c caller) first(context.Context) (Start, error) {
	if _, answered := c.request("read of the stream", false); !answered {
		return Start{}, errWalkFault
	}
	return Start{Seq: 7}, nil
}

type foundNoneCall func(ctx context.Context, n *Names, c caller) (judged bool)

var foundNoneCalls = map[string]foundNoneCall{
	"ensures": func(ctx context.Context, n *Names, c caller) bool {
		_, _, _ = n.Ensure(ctx, foundNoneLogical, CreateRequest{Create: c.create, First: c.first, Lower: 5})
		return true
	},
	"restarts": func(ctx context.Context, n *Names, c caller) bool {
		for range 3 {
			sel, err := n.SelectExisting(ctx, foundNoneLogical, c.create)
			switch {
			case err != nil || sel.Created:
				return true
			case sel.Missing || sel.Record.Current == "":
				if !sel.Unsettled {
					c.says()
				}
				return true
			}
			if _, err = n.Replace(ctx, sel, 9, c.create); !errors.Is(err, ErrConflict) {
				return true
			}
		}
		return true
	},
	"selects": func(ctx context.Context, n *Names, c caller) bool {
		if sel, err := n.Select(ctx, foundNoneLogical); err == nil && sel.Record.Current == "" {
			c.says()
		}
		return true
	},
	"deletes": func(ctx context.Context, n *Names, c caller) bool {
		if deleted, err := n.Delete(ctx, foundNoneLogical, nil); err == nil && !deleted.Deleted {
			c.says()
		}
		return false
	},
}

const (
	ensures       = "the other process ensures"
	replaces      = "the other process replaces"
	deletes       = "the other process deletes"
	givesUp       = "the other process gives an open operation up"
	fixedReplaced = "the cutover begins to replace the fixed name"
	vanishes      = "the consumer vanishes"
	after1        = ", and stops after change 1"
	after2        = ", and stops after change 2"
	after3        = ", and stops after change 3"
)

var foundNoneSetups = [][]string{
	{},
	{ensures}, {ensures + after1}, {ensures + after2},
	{ensures, vanishes}, {ensures, vanishes, ensures + after1}, {ensures, vanishes, ensures + after2},
	{ensures, replaces}, {ensures, replaces + after1}, {ensures, replaces + after2}, {ensures, replaces + after3},
	{ensures, replaces + after1, vanishes}, {ensures, replaces + after1, givesUp}, {ensures, replaces + after1, givesUp, vanishes},
	{ensures, deletes}, {ensures, deletes + after1}, {ensures, deletes + after2}, {ensures, deletes + after1, vanishes},
	{fixedReplaced}, {fixedReplaced, ensures + after1}, {fixedReplaced, ensures + after2}, {fixedReplaced, ensures + after3}, {fixedReplaced, ensures + after3, vanishes}, {fixedReplaced, ensures}, {fixedReplaced, ensures, vanishes},
}

func (s *foundNoneSearch) plays(t *testing.T, name string, call foundNoneCall, capacity int) {
	for _, setup := range foundNoneSetups {
		start := &foundNoneWalk{harness: newHarness(), t: t, now: time.Unix(1000, 0)}
		for _, act := range setup {
			start.acts(act)
		}
		start.server.capacity = capacity
		start.order = append(start.order, "the call begins")
		choices := &walkChoices{}
		for more := true; more; more = choices.next(s.changes) {
			s.runs++
			w := &foundNoneWalk{harness: start.copied(), t: t, s: s, deletes: name == "deletes", choices: choices, now: start.now.Add(time.Hour), order: slices.Clone(start.order), ids: map[string]int{}, writes: map[uint64]int{}}
			c := caller{w}
			cfg := w.config("p1", c, c)
			cfg.Found = func(_ context.Context, info *jetstream.ConsumerInfo) { w.finds(info) }
			cfg.FoundNone = func(context.Context) { w.says() }
			judged := call(context.Background(), New(cfg), c)
			w.requireTold("ended")
			if w.merged {
				continue
			}
			s.never[w.seen] = s.never[w.seen] || !w.surely
			if _, known := s.silent[w.seen]; !known && judged && !w.said && !w.blind && choices.made < s.changes {
				s.silent[w.seen] = w.order
			}
		}
	}
}

func (s *foundNoneSearch) faults() map[string][][]string {
	const wrongly, silently = "the call said that it found none, and there was none in no order that looks the same to it", "the call never said that it found none, and there was none in every order that looks the same to it"
	faults := maps.Clone(s.untold)
	for seen, order := range s.said {
		if !s.none[seen] {
			faults[wrongly] = append(faults[wrongly], order)
		}
	}
	for seen, order := range s.silent {
		if !s.never[seen] {
			faults[silently] = append(faults[silently], order)
		}
	}
	return faults
}

// In every short order of a call and another process, the call says that it found none only where the
// session had no consumer in an order that looks the same to it, and says so where it had none in all of
// them. A call that cannot read the record a second time goes on and need not say it, since that read
// serves the count alone. Controls: a call that says it on every changed record, or on none.
func TestTheNamesSayTheyFoundNoneInEveryShortOrder(t *testing.T) {
	t.Parallel()
	for name, call := range foundNoneCalls {
		for _, capacity := range []int{0, 1} {
			t.Run(fmt.Sprintf("the call %s, consumer limit %d", name, capacity), func(t *testing.T) {
				t.Parallel()
				s := &foundNoneSearch{worlds: map[uint64]struct{}{}, none: map[uint64]bool{}, never: map[uint64]bool{}, said: map[uint64][]string{}, silent: map[uint64][]string{}, untold: map[string][][]string{}, changes: foundNoneChanges}
				s.plays(t, name, call, capacity)
				t.Logf("%d orders over %d worlds, of which the call tells %d apart", s.runs, len(s.worlds), len(s.never))
				if len(s.worlds) < foundNoneWorlds {
					t.Errorf("the walk reached %d worlds, want at least %d", len(s.worlds), foundNoneWorlds)
				}
				for wrong, orders := range s.faults() {
					slices.SortFunc(orders, func(a, b []string) int { return len(a) - len(b) })
					for _, order := range orders[:min(3, len(orders))] {
						t.Errorf("%d times: %s:\n\t%s", len(orders), wrong, strings.Join(order, "\n\t"))
					}
				}
			})
		}
	}
}
