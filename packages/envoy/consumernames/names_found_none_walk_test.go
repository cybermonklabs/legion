package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// This walk plays every short order of one call of the names and one other process. Before each
// request of the call, the other process can act once, and each request can fail, or be made and
// lose its answer. The call must say that it found none exactly where a read of its own was made
// while the session had no consumer and no open replacement. The walk knows that from the store and
// the server, and does not ask the names.
//
// Both are right where the call cannot know. It reads that a consumer is gone, and then that the
// record names another: the record looks the same where another process replaced the old one, and
// where it made one after the old was gone. Or the record then holds another process's create: there
// was none before that create, and it can have landed by the time of the first read.

const foundNoneChanges = 2

var (
	errWalkFault   = errors.New("the request failed")
	errWalkStopped = errors.New("the other process stopped")
)

// walkChoices picks one way through every choice of a run, and then the next way.
type walkChoices struct {
	taken, of []int
	at        int
}

func (c *walkChoices) choose(of int) int {
	if c.at == len(c.taken) {
		c.taken, c.of = append(c.taken, 0), append(c.of, of)
	}
	c.at++
	return c.taken[c.at-1]
}

func (c *walkChoices) next(changes int) bool {
	c.at = 0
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
			return true
		}
		c.taken, c.of = c.taken[:i], c.of[:i]
	}
	return false
}

type foundNoneWalk struct {
	*harness
	t         *testing.T
	choices   *walkChoices
	now       time.Time
	order     []string
	said      bool
	knows     []string
	missed    string
	truly     bool
	must, may bool
}

const walkLogical = "ses-1"

func (w *foundNoneWalk) config(owner string, store Store, server Server) Config {
	cfg := w.names(owner).cfg
	cfg.Store, cfg.Server, cfg.Poll = store, server, time.Nanosecond
	cfg.Now = func() time.Time { return w.now }
	cfg.CreateBound = 24 * time.Hour
	return cfg
}

// none says that the session has no consumer and that no replacement is open.
func (w *foundNoneWalk) none() bool {
	record := w.store.records[walkLogical].record
	if record.Current != "" && w.server.holds(record.Current) {
		return false
	}
	op := record.Op
	return op == nil || op.Kind != OpReplace && !(op.Kind == OpCreate && w.server.holds(op.Candidate))
}

// other is the other process: a Names of its own that stops at the request it is told to.
type other struct {
	*foundNoneWalk
	stopsAt string
	stopped bool
}

func (o *other) request(name string) error {
	o.stopped = o.stopped || name == o.stopsAt
	if o.stopped {
		return errWalkStopped
	}
	return nil
}

func (o *other) State(ctx context.Context) (StoreState, error) { return o.store.State(ctx) }

func (o *other) Read(ctx context.Context, logical string) (Record, uint64, error) {
	o.now = o.now.Add(time.Second)
	if err := o.request("read"); err != nil {
		return Record{}, 0, err
	}
	return o.store.Read(ctx, logical)
}

func (o *other) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	if err := o.request("write"); err != nil {
		return 0, err
	}
	return o.store.Write(ctx, logical, record, revision)
}

func (o *other) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if err := o.request("info"); err != nil {
		return nil, err
	}
	return o.server.Info(ctx, name)
}

func (o *other) Delete(ctx context.Context, name string) (bool, error) {
	if err := o.request("delete"); err != nil {
		return false, err
	}
	return o.server.Delete(ctx, name)
}

func (o *other) create(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
	if err := o.request("create"); err != nil {
		return nil, err
	}
	info, err := o.server.create(walkLogical)(ctx, name, start)
	if stops := o.request("created"); stops != nil {
		return nil, stops
	}
	return info, err
}

func (w *foundNoneWalk) other(stopsAt string, act func(n *Names, create CreateFunc) error) func() {
	return func() {
		o := &other{foundNoneWalk: w, stopsAt: stopsAt}
		if err := act(New(w.config("p2", o, o)), o.create); err != nil && !o.stopped && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrConsumerLimit) {
			w.t.Fatalf("after %v the other process answered %v", w.order, err)
		}
	}
}

type otherAct struct {
	name string
	do   func()
}

func (w *foundNoneWalk) acts() []otherAct {
	ctx := context.Background()
	ensures := func(n *Names, create CreateFunc) error {
		_, _, err := n.Ensure(ctx, walkLogical, CreateRequest{Create: create, First: first(7)})
		return err
	}
	replaces := func(n *Names, create CreateFunc) error {
		sel, err := n.SelectExisting(ctx, walkLogical, create)
		if err != nil || sel.Missing || sel.Record.Current == "" || sel.Created {
			return err
		}
		_, err = n.Replace(ctx, sel, 9, create)
		return err
	}
	return []otherAct{
		{"nothing", func() {}},
		{"the consumer vanishes", func() { delete(w.server.consumers, w.store.records[walkLogical].record.Current) }},
		{"the other process ensures", w.other("", ensures)},
		{"the other process ensures, and stops before its create", w.other("create", ensures)},
		{"the other process ensures, and stops once its create landed", w.other("created", ensures)},
		{"the other process replaces", w.other("", replaces)},
		{"the other process replaces, and stops before its create", w.other("create", replaces)},
		{"the other process replaces, and stops once its create landed", w.other("created", replaces)},
		{"the other process replaces, and stops before its delete", w.other("delete", replaces)},
		{"the other process gives an open operation up", w.other("", func(n *Names, _ CreateFunc) error {
			_, err := n.Resolve(ctx, walkLogical)
			return err
		})},
		{"the other process deletes", w.other("", func(n *Names, _ CreateFunc) error { _, err := n.Delete(ctx, walkLogical, nil); return err })},
		{"the other process begins a delete and stops", w.other("delete", func(n *Names, _ CreateFunc) error { _, err := n.Delete(ctx, walkLogical, nil); return err })},
	}
}

// caller is the call under test.
type caller struct{ *foundNoneWalk }

// request lets the other process act, and then says how the request ends: it is made and answered,
// it is not made, or it is made and its answer is lost.
func (c caller) request(name string, writes bool) (made, answered bool) {
	acts := c.acts()
	if act := acts[c.choices.choose(len(acts))]; act.name != acts[0].name {
		c.order = append(c.order, act.name)
		act.do()
	}
	ends := []string{"", "fails", "loses its answer"}
	if !writes {
		ends = ends[:2]
	}
	end := ends[c.choices.choose(len(ends))]
	c.order = append(c.order, strings.TrimSpace("the call's "+name+" "+end))
	return end != "fails", end == ""
}

// learns keeps the names whose absence tells the call that the session has no consumer. While a
// replacement is open, none does.
func (c caller) learns(record Record) {
	c.knows = []string{record.Current}
	switch op := record.Op; {
	case op == nil:
	case op.Kind == OpReplace:
		c.knows = nil
	case op.Kind == OpCreate:
		c.knows = append(c.knows, op.Candidate)
	}
}

func (c caller) State(ctx context.Context) (StoreState, error) { return c.store.State(ctx) }

func (c caller) Read(ctx context.Context, logical string) (Record, uint64, error) {
	c.now = c.now.Add(time.Second)
	if _, answered := c.request("read of the record", false); !answered {
		return Record{}, 0, errWalkFault
	}
	record, revision, err := c.store.Read(ctx, logical)
	if err == nil || errors.Is(err, ErrNoRecord) {
		if c.missed != "" {
			creates := record.Op != nil && record.Op.Kind == OpCreate
			shows := creates || record.Current == "" || record.Current == c.missed
			c.must, c.may = c.must || c.truly && shows, c.may || c.truly || creates
			c.missed = ""
		}
		c.must = c.must || record.Current == "" && record.Op == nil
		c.learns(record)
	}
	return record, revision, err
}

func (c caller) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	made, answered := c.request("write of the record", true)
	if !made {
		return 0, errWalkFault
	}
	written, err := c.store.Write(ctx, logical, record, revision)
	if !answered {
		return 0, errWalkFault
	}
	if err == nil {
		c.must = c.must || c.missed != "" && c.truly
		c.missed = ""
		c.learns(record)
	}
	return written, err
}

func (c caller) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if _, answered := c.request("read of a consumer", false); !answered {
		return nil, errWalkFault
	}
	info, err := c.server.Info(ctx, name)
	if errors.Is(err, ErrNotFound) {
		if slices.Contains(c.knows, name) {
			c.missed, c.truly = name, c.none()
		}
	}
	return info, err
}

func (c caller) Delete(ctx context.Context, name string) (bool, error) {
	made, answered := c.request("delete", true)
	if !made {
		return false, errWalkFault
	}
	deleted, err := c.server.Delete(ctx, name)
	c.may = c.may || c.none()
	if !answered {
		return false, errWalkFault
	}
	return deleted, err
}

func (c caller) create(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
	made, answered := c.request("create", true)
	if !made {
		return nil, errWalkFault
	}
	info, err := c.server.create(walkLogical)(ctx, name, start)
	if !answered {
		return nil, errWalkFault
	}
	return info, err
}

func (c caller) first(context.Context) (Start, error) {
	if _, answered := c.request("read of the stream", false); !answered {
		return Start{}, errWalkFault
	}
	return Start{Seq: 7}, nil
}

// plays runs the call once, on one way through the choices.
func (w *foundNoneWalk) plays(restarts bool) {
	ctx := context.Background()
	c := caller{w}
	cfg := w.config("p1", c, c)
	cfg.FoundNone = func(context.Context) { w.said = true }
	n := New(cfg)
	if !restarts {
		_, _, _ = n.Ensure(ctx, walkLogical, CreateRequest{Create: c.create, First: c.first, Lower: 5})
		return
	}
	sel, err := n.SelectExisting(ctx, walkLogical, c.create)
	switch {
	case err != nil || sel.Created:
	case sel.Missing || sel.Record.Current == "":
		w.said = true
	default:
		_, _ = n.Replace(ctx, sel, 9, c.create)
	}
}

func TestTheNamesSayTheyFoundNoneInEveryShortOrder(t *testing.T) {
	t.Parallel()
	setups := [][]int{{}, {2}, {2, 1}, {2, 3}, {2, 6}, {2, 7}, {2, 8}, {2, 10}, {2, 11}, {3}, {4}, {2, 1, 3}, {2, 1, 4}, {2, 6, 1}, {2, 6, 9, 1}, {2, 11, 1}}
	for _, restarts := range []bool{false, true} {
		for _, capacity := range []int{0, 1} {
			t.Run(fmt.Sprintf("restart %t, consumer limit %d", restarts, capacity), func(t *testing.T) {
				t.Parallel()
				runs := 0
				faults := map[string]int{}
				for _, setup := range setups {
					choices := &walkChoices{}
					for {
						runs++
						w := &foundNoneWalk{harness: newHarness(), t: t, choices: choices, now: time.Unix(1000, 0)}
						for _, act := range setup {
							w.order = append(w.order, w.acts()[act].name)
							w.acts()[act].do()
						}
						w.server.capacity = capacity
						w.order = append(w.order, "the call begins")
						w.plays(restarts)
						wrong := ""
						switch {
						case w.must && !w.said:
							wrong = "the call read that there was none and never said so"
						case w.said && !w.must && !w.may:
							wrong = "the call said that it found none, and no read of its own was made while there was none"
						}
						if wrong != "" {
							if faults[wrong]++; faults[wrong] <= 3 {
								t.Errorf("%s:\n\t%s", wrong, strings.Join(w.order, "\n\t"))
							}
						}
						if !choices.next(foundNoneChanges) {
							break
						}
					}
				}
				t.Logf("%d orders, %v", runs, faults)
			})
		}
	}
}
