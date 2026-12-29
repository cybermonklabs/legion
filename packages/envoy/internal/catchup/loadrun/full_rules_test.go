//go:build catchupload

package loadrun

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

func TestFullFlags(t *testing.T) {
	for _, name := range []string{"full.scale", "full.disk", "full.parts", "full.sync", "full.control"} {
		if flag.Lookup(name) == nil {
			t.Errorf("the full-mailbox program has no -%s flag", name)
		}
	}
	for _, c := range []fullConfig{fullConfigOf(0, 1, 1), fullConfigOf(1.5, 1, 1), fullConfigOf(1, 0, 1), fullConfigOf(1, 1, -1)} {
		if c.validate() == nil {
			t.Errorf("scale %g, time %g and rate %g are taken", c.Scale, c.Time, c.Rate)
		}
	}
	for what, change := range map[string]func(c *fullConfig){
		"no time to return":                            func(c *fullConfig) { c.Return = 0 },
		"halted for less than 0 s":                     func(c *fullConfig) { c.Halted = -time.Second },
		"a slow server without its program":            func(c *fullConfig) { c.Slowed, c.Floor = []int{1}, time.Millisecond },
		"slow loads without a slow server":             func(c *fullConfig) { c.ReadFloor = time.Millisecond },
		"quick cached loads without slow ones":         func(c *fullConfig) { c.DiskOnly = true },
		"a gate that opens later than it has to":       func(c *fullConfig) { c.GateLeast, c.GateMost = 2*time.Second, time.Second },
		"a later gate that opens later than it has to": func(c *fullConfig) { c.GateLater, c.GateMost = 2*time.Second, time.Second },
		"a reader that holds less than nothing":        func(c *fullConfig) { c.OldHeld = -1 },
		"a gate that queues hold back longer":          func(c *fullConfig) { c.GateQueued, c.GateMost = 2*time.Second, time.Second },
		"two gates that are always open":               func(c *fullConfig) { c.Gates = 2 },
		"a third gate":                                 func(c *fullConfig) { c.Gates, c.GateMost = 3, time.Second },
		"a server without a processor":                 func(c *fullConfig) { c.ServerProcs = 0 },
		"a writer without a processor":                 func(c *fullConfig) { c.WriterProcs = 0 },
		"fewer than no sessions that share the copies": func(c *fullConfig) { c.Often = -1 },
	} {
		c := fullConfigOf(1, 1, 1)
		if change(&c); c.validate() == nil {
			t.Errorf("%s is taken", what)
		}
	}
	slowed := func(c *fullConfig) {
		c.Slowed, c.Floor, c.ReadFloor, c.ServerProcs = []int{0, 1, 2}, fullSyncFloor, fullReadFloor, 2
	}
	for what, change := range map[string]func(c *fullConfig){
		"at full size":                 func(*fullConfig) {},
		"with slow servers":            slowed,
		"with writes in groups":        func(c *fullConfig) { slowed(c); c.GateMost, c.StateEvery, c.WriterProcs = time.Second, time.Second, 1 },
		"whose cached loads are quick": func(c *fullConfig) { slowed(c); c.DiskOnly = true },
	} {
		c := fullConfigOf(1, 1, 1)
		if change(&c); !c.whole() {
			t.Errorf("a run %s is not whole", what)
		}
	}
	for what, change := range map[string]func(c *fullConfig){
		"with less time to return":     func(c *fullConfig) { c.Return = time.Minute },
		"with n1 halted":               func(c *fullConfig) { c.Halted = time.Minute },
		"with parts broken off":        func(c *fullConfig) { c.BreakOff = true },
		"with one slow server":         func(c *fullConfig) { slowed(c); c.Slowed = []int{1} },
		"with too fast a synced write": func(c *fullConfig) { slowed(c); c.Floor-- },
		"with too fast a load":         func(c *fullConfig) { slowed(c); c.ReadFloor-- },
		"with slow servers that have all of production's processors": func(c *fullConfig) { slowed(c); c.ServerProcs = plainServerProcs },
		"with fewer processors for the servers":                      func(c *fullConfig) { c.ServerProcs = 2 },
		"with more processors for the writers":                       func(c *fullConfig) { c.WriterProcs = fullWriterProcs + 1 },
		"with a burst before the takeover":                           func(c *fullConfig) { c.BurstFirst = true },
		"with its own number of busy sessions":                       func(c *fullConfig) { *c = c.sharedBy(200) },
	} {
		c := fullConfigOf(1, 1, 1)
		if change(&c); c.whole() {
			t.Errorf("a run %s is whole", what)
		}
	}
	given := *fullSync
	defer func() { *fullSync = given }()
	for settings, known := range map[string]bool{"always": true, "2m": true, "always,2m": true, "always,5m": false} {
		*fullSync = settings
		if err := fullConfigOf(1, 1, 1).validate(); (err == nil) != known {
			t.Errorf("-full.sync=%s: %v, want it taken: %t", settings, err, known)
		}
	}
}

// opened counts the blocks that a server reads again to find the last copy of a session: those that
// nobody has asked for in the 2 minutes that it keeps a block's subjects.
type opened struct {
	perBlock int
	used     map[int]float64
}

func (o *opened) at(seconds float64, number int) (cold bool) {
	block := number / o.perBlock
	before, ok := o.used[block]
	o.used[block] = seconds
	return !ok || seconds-before > 120
}

// TestFullRecipients simulates who gets each copy of the full run and of small ones: the shares have to
// be those of the bounds in the filling and in the load, each session that is away has its unread
// copies, and the full run opens more than the least number of cold blocks.
func TestFullRecipients(t *testing.T) {
	for _, row := range []struct {
		scale, rate float64
		held        int
		opens       bool
		often       int
	}{{1, 1, 38_700_000, true, 0}, {0.25, 0.3, 9_675_000, false, 0}, {0.0365, 1, 1_412_000, false, 0}, {0.0365, 1, 1_412_000, false, 186}, {0.004, 0.1, 155_000, false, 0}} {
		c := fullConfigOf(row.scale, 1, row.rate).sharedBy(row.often)
		ahead := row.held / 100
		who, err := newFullRecipients(c, row.held, ahead)
		if err != nil {
			t.Fatal(err)
		}
		last := make([]int, c.sessions())
		unread := make([]int, c.sessions())
		copies := make([]int, c.sessions())
		filled, loaded := fullDistances{c: c}, fullDistances{c: c}
		n := 0
		get := func(count *fullDistances) (before int) {
			n++
			session := who.next()
			before = last[session]
			back := 0
			if before != 0 {
				back = n - before
			}
			count.add(uint64(back))
			last[session] = n
			copies[session]++
			if n > ahead {
				unread[session]++
			}
			return before
		}
		// No session has a last copy 5.2 million copies back before the filling is that long.
		early := fullDistances{c: c}
		for n < ahead+row.held {
			if float64(n) < 5_500_000*row.scale {
				get(&early)
			} else {
				get(&filled)
			}
		}
		for session := c.Present; session < c.Present+c.Away+c.Long; session++ {
			want := 116
			if session >= c.Present+c.Away {
				want = 1900
			}
			if got := unread[session]; got < want-3 || got > want+3 {
				t.Errorf("scale %g: %s has %d unread copies, want %d", row.scale, c.name(session), got, want)
				break
			}
		}
		blocks := opened{perBlock: 2370, used: map[int]float64{}}
		seconds, uncounted := 0.0, fullDistances{c: c}
		run := func(count *fullDistances, copiesASecond, minutes float64) (cold float64) {
			copies := int(copiesASecond * minutes * 60)
			for range copies {
				seconds += 1 / copiesASecond
				before := get(count)
				blocks.at(seconds, n)
				if before != 0 && blocks.at(seconds, before) {
					cold++
				}
			}
			return cold / (minutes * 60)
		}
		for setting := range 2 {
			who.wide = row.scale == 1
			// The first minutes read every block for the first time, and would flatter the count.
			run(&loaded, c.Copies, 3)
			clear(copies)
			steady := run(&loaded, c.Copies, 27)
			most := float64(slices.Max(copies)) / (27 * 60)
			t.Logf("scale %g with %d busy sessions set: the busiest gets %.2f copies a second in the steady load", row.scale, row.often, most)
			if (row.scale == 1 || row.often != 0) && (most < 1.15 || most > 1.4) {
				t.Errorf("scale %g with %d busy sessions set: the busiest gets %.2f copies a second, want about 1.2", row.scale, row.often, most)
			}
			peak := run(&loaded, c.BusyCopies, 2)
			run(&loaded, c.Copies, 3)
			t.Logf("scale %g setting %d: %.2f cold blocks a second in the steady load, %.2f at the peak, %d waits for a session far enough back", row.scale, setting, steady, peak, who.missed)
			if row.opens && (steady < 1.6 || peak < 3.2) {
				t.Errorf("scale %g: %.2f and %.2f cold blocks a second, want at least 1.5 and 3 with some room", row.scale, steady, peak)
			}
			who.wide = false
			run(&uncounted, c.Copies, 95)
		}
		for _, count := range []struct {
			what string
			fullDistances
		}{{"filling", filled}, {"load", loaded}} {
			for i, want := range []float64{0.063, 0.009, 0.0013} {
				t.Logf("scale %g %s: %.3f%% of %d copies, want %.3f%%", row.scale, count.what, 100*count.share(i), count.copies, 100*want)
				if got := count.share(i); got < want*0.95 || got > want*1.05 {
					t.Errorf("scale %g %s: a share of %.5f, want %.5f", row.scale, count.what, got, want)
				}
			}
		}
	}
	few := fullConfigOf(1, 1, 1)
	few.Present = 15_000
	if _, err := newFullRecipients(few, 38_700_000, 387_000); err == nil {
		t.Error("19,300 sessions carry shares that take at least 21,189")
	}
}

// fullRulesRun is a run with rows and no server.
func fullRulesRun(t *testing.T) *fullRun {
	r := &fullRun{plainRun: &plainRun{t: t, artifacts: t.TempDir()}, c: fullConfigOf(0.004, 1, 1)}
	phase := "rules"
	r.phase.Store(&phase)
	r.newest = make([]uint64, r.c.sessions())
	r.openRows("rules")
	return r
}

func (r *fullRun) brokenBounds() (broken []string) {
	for _, check := range r.checks {
		if check.Judged && !check.Pass {
			broken = append(broken, check.What)
		}
	}
	return broken
}

// TestFullMinutes feeds the bounds by minute with what no run has to show them.
func TestFullMinutes(t *testing.T) {
	from := time.Unix(1_000_000, 0)
	each := func(minutes ...float64) (times []plainTime) {
		for minute, took := range minutes {
			if took < 0 {
				continue
			}
			for second := range 60 {
				times = append(times, plainTime{from.Add(time.Duration(minute*60+second) * time.Second), took})
			}
		}
		return times
	}
	for _, row := range []struct {
		name  string
		times []plainTime
		held  bool
	}{
		{"every minute within the bound", each(0.1, 0.2, 0.3), true},
		{"one slow minute", each(0.1, 1.2, 0.3), false},
		{"a minute without a sample", each(0.1, -1, 0.3), false},
		{"no sample at all", nil, false},
		{"an answer that never came", append(each(0.1, 0.1, 0.1), plainTime{from.Add(time.Minute), math.Inf(1)}), false},
	} {
		r := fullRulesRun(t)
		r.eachMinute("1", row.name, "a write", row.times, from, from.Add(3*time.Minute), 1, "s")
		if broken := r.brokenBounds(); (len(broken) == 0) != row.held {
			t.Errorf("%s: broken bounds %q, want held %t", row.name, broken, row.held)
		}
	}
	if minutes := fullMinutes(each(1, 1), from, from.Add(130*time.Second)); len(minutes) != 2 {
		t.Errorf("130 seconds are %d minutes, want 2", len(minutes))
	}
}

// TestFullNumbersKept feeds the bound of a takeover with a number that comes late and one that goes down.
func TestFullNumbersKept(t *testing.T) {
	since := time.Unix(1_000_000, 0)
	at := func(seconds float64) time.Time { return since.Add(time.Duration(seconds * float64(time.Second))) }
	for _, row := range []struct {
		name string
		kept []fullNumberAt
		held bool
	}{
		{"a second behind", []fullNumberAt{{time.Time{}, 5}, {at(-5), 10}, {at(11), 20}}, true},
		{"three seconds behind", []fullNumberAt{{time.Time{}, 5}, {at(-5), 10}, {at(13), 20}}, false},
		{"behind when the time for the takeover is over", []fullNumberAt{{time.Time{}, 5}, {at(1), 10}, {at(11), 20}}, false},
		{"never", []fullNumberAt{{time.Time{}, 5}, {at(-5), 10}}, false},
		{"goes down", []fullNumberAt{{time.Time{}, 5}, {at(-5), 10}, {at(11), 20}, {at(12), 19}}, false},
	} {
		r := fullRulesRun(t)
		ledger := newFullLedger(r.c, "log", r.newest)
		ledger.copied(fullStored{number: 10, at: at(-20).UnixNano()})
		ledger.copied(fullStored{number: 20, at: at(10).UnixNano()})
		r.judgeNumbersKept(row.name, ledger, map[int][]fullNumberAt{0: row.kept}, since, at(60))
		if broken := r.brokenBounds(); (len(broken) == 0) != row.held {
			t.Errorf("%s: broken bounds %q, want held %t", row.name, broken, row.held)
		}
	}
}

// TestFullGaps feeds the bounds of the ended copies with a session that is told twice, one that is told and
// lost nothing, and one that lost copies and is not told.
func TestFullGaps(t *testing.T) {
	for _, row := range []struct {
		name string
		told []int
		lost map[int]int
		held bool
	}{
		{"each once", []int{1, 2}, map[int]int{1: 5, 2: 1}, true},
		{"twice", []int{1, 1}, map[int]int{1: 5}, false},
		{"without a gap", []int{1, 3}, map[int]int{1: 5}, false},
		{"not told", []int{1}, map[int]int{1: 5, 2: 1}, false},
	} {
		r := fullRulesRun(t)
		for _, session := range row.told {
			r.currentRows().row("gaps", r.c.name(session), time.Now(), 1, 2)
		}
		r.judgeGaps(row.name, time.Now().Add(-time.Minute), row.lost)
		if broken := r.brokenBounds(); (len(broken) == 0) != row.held {
			t.Errorf("%s: broken bounds %q, want held %t", row.name, broken, row.held)
		}
	}
}

// fullMessageBytes is a message as a server keeps it in a block.
func fullMessageBytes(number uint64, subject, header, body string) []byte {
	size := 22 + len(subject) + len(body) + 8
	length := uint32(size)
	if header != "" {
		size += 4 + len(header)
		length = uint32(size) | 1<<31
	}
	data := binary.LittleEndian.AppendUint32(nil, length)
	data = binary.LittleEndian.AppendUint64(data, number)
	data = binary.LittleEndian.AppendUint64(data, 77)
	data = binary.LittleEndian.AppendUint16(data, uint16(len(subject)))
	data = append(data, subject...)
	if header != "" {
		data = binary.LittleEndian.AppendUint32(data, uint32(len(header)))
		data = append(data, header...)
	}
	return append(append(data, body...), "checksum"...)
}

// TestFullScanBlock reads a block written by hand, whose last message is cut, as that of a server that is
// still writing is.
func TestFullScanBlock(t *testing.T) {
	header := "NATS/1.0\r\nFull-From: log/9\r\nFull-Before: 3\r\n\r\n"
	block := append(fullMessageBytes(4, "mail.present000001.aa", header, "hello"), fullMessageBytes(5|1<<63, "", "", "removed")...)
	block = append(block, fullMessageBytes(6, "mail.present000002.bb", "NATS/1.0\r\nFull-From: log/10\r\nFull-Before: 5\r\n\r\n", "")...)
	block = append(block, fullMessageBytes(7, "mail.present000001.aa", header, "cut")[:40]...)
	c := fullConfigOf(0.004, 1, 1)
	var got []fullStored
	if err := fullScanBlock(block, func(record fullRecord) error {
		copied, err := c.stored(record)
		got = append(got, copied)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []fullStored{
		{number: 4, at: 77, session: 1, log: "log", message: 9, before: 3, rights: "aa"},
		{number: 6, at: 77, session: 2, log: "log", message: 10, before: 5, rights: "bb"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("the block holds %+v, want %+v", got, want)
	}
	if err := fullScanBlock(make([]byte, 64), func(fullRecord) error { return nil }); err == nil {
		t.Error("a message of no bytes is taken")
	}
}

// TestFullRows writes rows and reads them back, with the cut last line of a process that was killed.
func TestFullRows(t *testing.T) {
	dir := t.TempDir()
	rows := newFullRows(dir, "a")
	at := time.Unix(0, 1_234_567_890_123)
	rows.row("gaps", "present000001", at, 3, uint64(9))
	rows.row("gaps", "present000002", time.Time{}, 4, uint64(10))
	rows.close()
	name := filepath.Join(dir, "gaps-a.tsv")
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, append(body, "present0000"...), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := fullEachRow(dir, "gaps", func(process string, row fullCells) {
		got = append(got, process+" "+row.text("session"))
		if row.text("session") == "present000001" && (!row.time("at").Equal(at) || row.number("gone") != 9) {
			t.Errorf("the first row is read back as %q", row.values)
		}
		if row.text("session") == "present000002" && !row.time("at").IsZero() {
			t.Errorf("a moment that never came is %s", row.time("at"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a present000001,a present000002" {
		t.Errorf("the rows are %q", got)
	}
}

// TestFullWorth has a run at full size fail for each bound and each control that it leaves out, and a small
// one count the bounds.
func TestFullWorth(t *testing.T) {
	const most = "search,pace,condition,number,hold"
	for _, row := range []struct {
		name              string
		scale, time, rate float64
		parts, settings   string
		controls          string
		unshown, unseen   []string
		broken, twice     int
		lacks             bool
		text, brokeOff    string
		sound             bool
		missing, unjudged int
	}{
		{name: "whole", parts: fullAllParts, settings: "always", text: "it holds: 9 bounds", sound: true},
		{name: "whole, two numbers near their bound", parts: fullAllParts, settings: fullAllSettings, twice: 2, text: "2 of them lie within a fifth of their limit and have to run twice", sound: true},
		{name: "whole, above the rate", rate: 1.5, parts: fullAllParts, settings: fullAllSettings, lacks: true, text: "none: too small", missing: 1},
		{name: "whole, a bound left out", parts: fullAllParts, settings: fullAllSettings, lacks: true, text: "none: too small", missing: 1},
		{name: "whole, two bounds broken", parts: fullAllParts, settings: fullAllSettings, broken: 2, text: "it does not hold: 2 of 9"},
		{name: "whole, a control not shown", parts: fullAllParts, settings: fullAllSettings, unshown: []string{"pace"}, text: "NOT PASSED: 9 bounds hold, but no call has shown the controls pace"},
		{name: "without a part", parts: "load,takeover,still,stop,kill,away", settings: fullAllSettings, text: "none for the whole"},
		{name: "without a setting", parts: fullAllParts, settings: "2m", text: "none for the whole"},
		{name: "with a setting to compare with", parts: fullAllParts, settings: fullKnownSettings, text: "it holds: 9 bounds", sound: true},
		{name: "all controls alone", settings: fullAllSettings, controls: fullAllControls, unshown: []string{"pace"}, text: "none about the form", sound: true},
		{name: "controls alone without one", settings: fullAllSettings, controls: most, text: "ran only"},
		{name: "a control that nothing saw", settings: fullAllSettings, controls: fullAllControls, unseen: []string{"hold"}, text: "not seen are the controls hold"},
		{name: "a control that nothing saw beside the parts", parts: fullAllParts, settings: fullAllSettings, controls: fullAllControls, unseen: []string{"condition", "message"}, unshown: []string{"condition", "message"}, broken: 1, text: "none for part 5, since this call did not show the controls condition, message: of the bounds of the other parts 1 of 9"},
		{name: "whole, the parts ended early", parts: fullAllParts, settings: fullAllSettings, controls: fullAllControls, brokeOff: "always server is killed", lacks: true, missing: 1, text: `the parts ended early, in "always server is killed", and until then 0 of 9 bounds did not hold`},
		{name: "small, the parts ended early", scale: 0.5, parts: fullAllParts, settings: fullAllSettings, brokeOff: "always server is killed", text: "the parts ended early"},
		{name: "small", scale: 0.5, parts: fullAllParts, settings: fullAllSettings, lacks: true, text: "did not judge 1 bounds", sound: true, unjudged: 1},
		{name: "short", time: 0.5, parts: fullAllParts, settings: fullAllSettings, lacks: true, text: "did not judge 1 bounds", sound: true, unjudged: 1},
		{name: "slow", rate: 0.5, parts: fullAllParts, settings: fullAllSettings, lacks: true, text: "did not judge 1 bounds", sound: true, unjudged: 1},
	} {
		r := fullRulesRun(t)
		r.c = fullConfigOf(cmp.Or(row.scale, 1), cmp.Or(row.time, 1), cmp.Or(row.rate, 1))
		r.unseen, r.brokeOff = row.unseen, row.brokeOff
		if row.lacks {
			r.lacks(false, "too small")
		}
		text, sound := r.worth(row.parts, row.settings, row.controls, row.unshown, 9, row.broken, row.twice)
		if !strings.Contains(text, row.text) || sound != row.sound {
			t.Errorf("%s: %q, sound %t", row.name, text, sound)
		}
		if len(r.missing) != row.missing || r.unjudged != row.unjudged {
			t.Errorf("%s: %d missing and %d not judged", row.name, len(r.missing), r.unjudged)
		}
	}
}

// TestFullShown has a full run take a control as shown only where a call saw it at full size.
func TestFullShown(t *testing.T) {
	dir := t.TempDir()
	want := func(what string, unshown ...string) {
		t.Helper()
		got, err := fullUnshown(filepath.Join(dir, fullShownFile))
		if err != nil || strings.Join(got, ",") != strings.Join(unshown, ",") {
			t.Errorf("%s: not shown are %v, %v, want %v", what, got, err, unshown)
		}
	}
	show := func(control, verdict string, whole bool) {
		t.Helper()
		if err := fullShow(dir, fullShown{control, verdict, whole}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := fullUnshown(""); err != nil || len(got) != 6 {
		t.Errorf("without a file %v are not shown, %v, want all 6", got, err)
	}
	if _, err := fullUnshown(filepath.Join(dir, "none.tsv")); err == nil {
		t.Error("a file that is not there is taken")
	}
	for _, control := range []string{"search", "condition", "number"} {
		show(control, fullShownSeen, true)
	}
	show("hold", fullShownSeen, false)
	show("pace", fullShownUnjudged, true)
	want("one too small, one not judged and one that did not run", "pace", "hold", "message")
	show("hold", fullShownSeen, true)
	show("pace", fullShownSeen, true)
	show("message", fullShownSeen, true)
	want("all")
	show("message", fullShownUnseen, true)
	want("one that a later call did not see", "message")
	own := t.TempDir()
	for _, shown := range []fullShown{{"message", fullShownSeen, true}, {"hold", fullShownUnseen, true}} {
		if err := fullShow(own, shown); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := fullUnshown(filepath.Join(dir, fullShownFile), filepath.Join(own, fullShownFile)); err != nil || strings.Join(got, ",") != "hold" {
		t.Errorf("with what this call has shown not shown are %v, %v, want hold", got, err)
	}
}

// TestFullPace has made-up sessions come back on both sides of the quarter: with less than that through at
// the first look the wait ends there, and with a quarter it goes on to the limit. Both count as seen where
// one never has its copies, and neither where all have them in time.
func TestFullPace(t *testing.T) {
	const look, limit = 100 * time.Millisecond, 400 * time.Millisecond
	for _, row := range []struct {
		name           string
		early, later   int
		look           time.Duration
		least, most    time.Duration
		late           int
		seen, soundRun bool
	}{
		{name: "one of eight at the look", early: 1, later: 8, look: look, least: look, most: limit - 100*time.Millisecond, late: 7, seen: true},
		{name: "a quarter at the look, and the rest never", early: 2, look: look, least: limit, most: 5 * time.Second, late: 6, seen: true},
		{name: "a quarter at the look, and the rest in time", early: 2, later: 6, look: look, least: look, most: limit},
		{name: "one of eight in a sound run, and the rest in time", early: 1, later: 7, least: look, most: limit},
	} {
		r := fullRulesRun(t)
		r.ctx, r.control, r.comparing, r.label = t.Context(), "control pace: ", true, "control pace"
		let := time.Now()
		sessions, back := make([]int, 8), map[int]*fullSession{}
		for i := range sessions {
			sessions[i] = r.c.Present + i
			back[sessions[i]] = &fullSession{caught: make(chan time.Time, 1)}
		}
		// The first ones in the order of the wait are the last ones through.
		for i := range row.early {
			back[sessions[7-i]].caught <- let.Add(10 * time.Millisecond)
		}
		later := time.AfterFunc(look+100*time.Millisecond, func() {
			for i := range min(row.later, 8-row.early) {
				back[sessions[i]].caught <- time.Now()
			}
		})
		longest, late := r.awaited("control pace", sessions, back, fullCaught, let, limit, row.look)
		took := time.Since(let)
		later.Stop()
		if took < row.least || took > row.most || late != row.late {
			t.Errorf("%s: over after %s with %d late, want %s to %s with %d", row.name, took, late, row.least, row.most, row.late)
		}
		r.atMost(r.question("4"), fmt.Sprintf("control pace the long absent come back: time until each of %d sessions has all of its copies", len(sessions)), longest, 2400, "s")
		if failed, _ := r.sees("pace", "2m", 0); (len(failed) != 0) != row.seen {
			t.Errorf("%s: seen by %v, want %t", row.name, failed, row.seen)
		}
	}
}

// TestFullSees has part 2 see the searches of the heartbeats, and no bound that the sound run missed as well.
func TestFullSees(t *testing.T) {
	r := fullRulesRun(t)
	r.atMost("2", "2m load: requests that search the mailbox by subject", 0, 0, "requests")
	r.atMost("1", "2m steady: a copy's write: p99 of the whole", 1.4, 1, "s")
	first := len(r.checks)
	r.label, r.control, r.comparing = "control search", "control search: ", true
	r.atMost(r.question("2"), "control search load: requests that search the mailbox by subject", 163_754, 0, "requests")
	if failed, _ := r.sees("search", "2m", first); len(failed) != 1 {
		t.Errorf("163,754 searches are seen by %v", failed)
	}
	first = len(r.checks)
	r.label, r.control = "control hold", "control hold: "
	r.atMost(r.question("1"), "control hold steady: a copy's write: p99 of the whole", 4, 1, "s")
	if failed, _ := r.sees("hold", "2m", first); len(failed) != 0 {
		t.Errorf("a bound that the sound run missed as well sees the control: %v", failed)
	}
	if got := r.verdictOf("pace", false); got != fullShownUnjudged || r.unjudged != 1 {
		t.Errorf("a small run says of the pace: %s, with %d not judged", got, r.unjudged)
	}
	r.c = fullConfigOf(1, 1, 1)
	if got := r.verdictOf("pace", false); got != fullShownUnseen {
		t.Errorf("a full run says of a pace that nothing saw: %s", got)
	}
}

// TestFullPlannedLate has the full run judge the way of a copy, and a size at which a few sessions share all
// copies not.
func TestFullPlannedLate(t *testing.T) {
	for _, row := range []struct {
		scale, rate, copies, least, most float64
	}{{1, 1, 240, 0.004, 0.005}, {1, 1, 500, 0.006, 0.0075}, {0.0365, 1, 240, 0.05, 0.08}} {
		c := fullConfigOf(row.scale, 1, row.rate)
		who, err := newFullRecipients(c, int(38_700_000*row.scale), int(387_000*row.scale))
		if err != nil {
			t.Fatal(err)
		}
		if late := who.plannedLate(row.copies); late < row.least || late > row.most {
			t.Errorf("%g copies a second at scale %g: %.4f of them late", row.copies, row.scale, late)
		}
	}
}

// TestFullKept has a copy count as gone only where the mailbox begins behind it.
func TestFullKept(t *testing.T) {
	copied := fullCopy{fullStored: fullStored{number: 50}}
	for _, row := range []struct {
		name          string
		refused       int
		first, last   uint64
		gone, damaged bool
		asked         int
	}{
		{"there", 0, 1, 90, false, false, 1},
		{"there when it is asked again", 3, 1, 90, false, false, 4},
		{"the first one, there when it is asked again", 1, 50, 90, false, false, 2},
		{"behind the first one", 1 << 30, 51, 90, true, false, 1},
		{"never there, and not behind the first one", 1 << 30, 1, 90, true, true, fullAsks},
		{"not yet at a leader that is behind", fullAsks + 3, 1, 49, false, false, fullAsks + 4},
	} {
		asked := 0
		got, damaged, err := fullKept(t.Context(), 50, time.Microsecond, func(context.Context) (fullCopy, error) {
			if asked++; asked <= row.refused {
				return fullCopy{}, errPlainNoCopy
			}
			return copied, nil
		}, func(context.Context) (uint64, uint64, error) { return row.first, row.last, nil })
		if gone := errors.Is(err, errPlainNoCopy); gone != row.gone || damaged != row.damaged || asked != row.asked || !gone && got.number != 50 {
			t.Errorf("%s: %+v, damaged %t, %v after %d tries", row.name, got.fullStored, damaged, err, asked)
		}
	}
}

// TestFullKeptBeyond has the time end while a copy is asked for. Only a mailbox that ended before the number when it
// last said so is said to end there, wherever the time ran out.
func TestFullKeptBeyond(t *testing.T) {
	for _, row := range []struct {
		name string
		// lasts is the mailbox's last number each time that it is asked for. copyOwed and boundsOwed are the first
		// question for the copy and for the last number that has no answer, and 0 where each has one.
		lasts                []uint64
		copyOwed, boundsOwed int
		beyond               bool
	}{
		{"in the pause", []uint64{40}, 0, 0, true},
		{"while the copy is owed", []uint64{40}, 3, 0, true},
		{"while the bounds are owed", []uint64{40}, 0, 3, true},
		{"before the mailbox said anything", []uint64{40}, 1, 0, false},
		{"while the copy is owed by a mailbox that goes on behind it", []uint64{60}, 3, 0, false},
		{"while the copy is owed by a mailbox that has come to it", []uint64{40, 50}, 3, 0, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
			defer stop()
			copies, bounds := 0, 0
			_, damaged, err := fullKept(ctx, 50, 50*time.Millisecond, func(ctx context.Context) (fullCopy, error) {
				if copies++; row.copyOwed != 0 && copies >= row.copyOwed {
					<-ctx.Done()
					return fullCopy{}, ctx.Err()
				}
				return fullCopy{}, errPlainNoCopy
			}, func(ctx context.Context) (uint64, uint64, error) {
				if bounds++; row.boundsOwed != 0 && bounds >= row.boundsOwed {
					<-ctx.Done()
					return 0, 0, ctx.Err()
				}
				return 1, row.lasts[min(bounds, len(row.lasts))-1], nil
			})
			if damaged || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errFullBeyond) != row.beyond || strings.Contains(err.Error(), "\n") {
				t.Errorf("%s: %q, damaged %t", row.name, err, damaged)
			}
		})
	}
}

// TestFullAllAlerts has one alert fail the run, also one that no part looks at.
func TestFullAllAlerts(t *testing.T) {
	r := fullRulesRun(t)
	r.judgeAllAlerts()
	if len(r.failed("store")) != 0 {
		t.Errorf("a run without an alert fails: %+v", r.failed("store"))
	}
	r.openRows("always")
	r.currentRows().row("alerts", time.Now(), "present000001", "copy 7 is not there")
	r.openRows("2m")
	r.judgeAllAlerts()
	if len(r.failed("store")) != 1 {
		t.Errorf("a run with an alert in its first setting has %d failed bounds", len(r.failed("store")))
	}
}

func TestFullOwnDisk(t *testing.T) {
	usage := "rchar: 9\nsyscw: 33\nread_bytes: 4096\nwrite_bytes: 8192\ncancelled_write_bytes: 7\n"
	for _, name := range []string{"loadrun.test", "a b) c"} {
		if got := fullOwnOf(usage, "12 ("+name+") S 1 2 3 4 5 6 70 80 90 100 110"); got != (fullOwn{4096, 8192, 90, 33}) {
			t.Errorf("%q: %+v, want 4096 read, 8192 written and 90 major faults", name, got)
		}
	}
	if got := fullOwnOf("", ""); got != (fullOwn{}) {
		t.Errorf("a process that is gone: %+v", got)
	}
}

// TestFullPasses has 400 made-up sessions return with 116 copies each. Where they come at once, but for the
// first few after the reader has begun, it goes through the mailbox once for all. Where they come one after the
// other over the whole pass, the first ones wait for no more than that pass and the blocks for which it goes
// back, and nobody for more than two.
func TestFullPasses(t *testing.T) {
	const copies, stretch, sessions, each, back = 4_000_000, 2_323, 400, 116, 168
	const once = copies/stretch + 1
	for _, row := range []struct {
		name                 string
		come                 int
		most, first, longest int
	}{
		{"40 with each block", 40, once * 11 / 10, once * 11 / 10, once * 11 / 10},
		{"one with every fourth block", 0, 3 * once, once + back, 2*once + back},
	} {
		random := rand.New(rand.NewPCG(1, 2))
		numbers, waiting := map[string][]uint64{}, map[string]*fullWaiting{}
		asked, waited := make([]int, sessions), make([]int, sessions)
		came, reads := 0, 0
		ask := func(count int) {
			for ; count > 0 && came < sessions; count-- {
				name := fmt.Sprint(came)
				for range each {
					numbers[name] = append(numbers[name], 1+random.Uint64N(copies))
				}
				slices.Sort(numbers[name])
				waiting[name] = &fullWaiting{sid: name, next: numbers[name][each-1]}
				asked[came], came = reads, came+1
			}
		}
		ask(3)
		pass, got := fullPass{back: back}, 0
		for from := pass.next(waiting); from != 0; from = pass.next(waiting) {
			reads++
			until := max(from, stretch+1) - stretch
			for name, session := range waiting {
				left := numbers[name]
				for session.next <= from && len(left) != 0 && left[len(left)-1] >= until {
					left, got = left[:len(left)-1], got+1
				}
				if numbers[name] = left; len(left) != 0 {
					session.next = left[len(left)-1]
					continue
				}
				waited[must(strconv.Atoi(name))] = reads - asked[must(strconv.Atoi(name))]
				delete(waiting, name)
			}
			pass.passed(until)
			if count := row.come; count != 0 {
				ask(count)
			} else if reads%4 == 0 {
				ask(1)
			}
		}
		first, longest := slices.Max(waited[:10]), slices.Max(waited)
		t.Logf("%s: %d blocks read of a mailbox of %d, the first ten waited for %d, the longest for %d", row.name, reads, once, first, longest)
		if got != sessions*each || reads > row.most || first > row.first || longest > row.longest {
			t.Errorf("%s: %d of %d copies after %d blocks, want at most %d; the first ten waited for %d, want %d; the longest %d, want %d", row.name, got, sessions*each, reads, row.most, first, row.first, longest, row.longest)
		}
	}
}

// fullSeconds is n seconds after from.
func fullSeconds(from time.Time, n float64) time.Time {
	return from.Add(time.Duration(n * float64(time.Second)))
}

// TestFullBusyLost has part 2 judge the wait of a quiet session for a lost live text, and not that of the
// session of the bursts, which its lost answers hold up. The control that holds back numbers is seen by a text
// whose number it held back alone.
func TestFullBusyLost(t *testing.T) {
	from := time.Now()
	r := fullRulesRun(t)
	r.c.Lose = 20
	held, other := uint64(0), uint64(0)
	for message := uint64(1); held == 0 || other == 0; message++ {
		if lost, _ := fullLot("live", r.c.name(7), message, r.c.Lose); !lost {
			continue
		}
		if fullHeldBack(r.c.name(7), message, r.c.Lose) {
			held = message
		} else {
			other = message
		}
	}
	for _, row := range []struct {
		name         string
		session      int
		message      uint64
		waits        float64
		holds, shows bool
	}{
		{"the busy session waits for 28 s", fullBusySession, other, 28, true, false},
		{"a quiet one waits for 28 s", 7, other, 28, false, false},
		{"a quiet one waits for 28 s, and its number was held back", 7, held, 28, false, true},
		{"a quiet one waits for 12 s, and its number was held back", 7, held, 12, true, false},
	} {
		seen := &fullSeen{}
		for i, each := range []struct {
			session int
			message uint64
			waits   float64
		}{{9, other, 3}, {row.session, row.message, row.waits}} {
			number := uint64(100 + i)
			seen.lost = append(seen.lost, fullLostText{each.session, number, each.message, fullSeconds(from, 5)})
			seen.received = append(seen.received, fullReceived{session: each.session, message: each.message, number: number, stored: fullSeconds(from, 5), got: fullSeconds(from, 5+each.waits), how: "read"})
		}
		r.checks, r.control, r.comparing, r.label = nil, "", false, "2m"
		r.judgeLost("2m steady", seen, from, fullSeconds(from, 60), 20*time.Second)
		if held := len(r.failed("2")) == 0; held != row.holds {
			t.Errorf("%s: part 2 holds: %t, want %t", row.name, held, row.holds)
		}
		r.checks, r.control, r.comparing, r.label = nil, "control number: ", true, "control number"
		r.judgeLost("control number steady", seen, from, fullSeconds(from, 60), 20*time.Second)
		if failed, _ := r.sees("number", "2m", 0); (len(failed) != 0) != row.shows {
			t.Errorf("%s: the control is seen by %v, want %t", row.name, failed, row.shows)
		}
	}
}

// fullStoredRun is a run whose mailbox holds three copies of one session behind each other: the answer to the
// first two came, and the writer found the third stored late seconds after the search had ended.
func fullStoredRun(t *testing.T, from time.Time, late float64) (*fullRun, *fullSeen, *fullLedger) {
	r := fullRulesRun(t)
	seen := &fullSeen{kinds: map[uint64]string{}, appends: []fullAppended{
		{7, 1, 11, 10, from, from, fullSeconds(from, 0.01)},
		{7, 2, 12, 11, fullSeconds(from, 1), fullSeconds(from, 1), fullSeconds(from, 8.5)},
	}, found: []fullAppended{{session: 7, message: 3, queued: fullSeconds(from, 2), answered: fullSeconds(from, 8+late)}}}
	ledger := newFullLedger(r.c, "log", r.newest)
	for i := range uint64(3) {
		ledger.copied(fullStored{number: 11 + i, session: 7, log: "log", message: 1 + i, before: 10 + i, at: from.UnixNano()})
	}
	return r, seen, ledger
}

// TestFullStillAgain has part 6 run a second time where, and only where, the mailbox stood still for too short
// a time, and no third time. The second pass counts from the first one's last search.
func TestFullStillAgain(t *testing.T) {
	untold := errors.New("the server opened none of the blocks of the trial")
	for _, row := range []struct {
		name            string
		stood           []float64
		trial           error
		passes, missing int
	}{
		{"it stood still", []float64{8, 8}, nil, 1, 0},
		{"too short, and then long enough", []float64{3.8, 8}, nil, 2, 0},
		{"too short twice", []float64{3.8, 4.9, 8}, nil, 2, 1},
		{"a trial that said nothing, and then long enough", []float64{0.6, 8}, untold, 2, 0},
		{"a trial that said nothing, and was long enough", []float64{6, 8}, untold, 1, 0},
	} {
		r := fullRulesRun(t)
		r.c, r.label, r.restarted = fullConfigOf(1, 1, 1), "always", time.Now()
		var phases []string
		since := r.restarted
		r.standsStill(func(phase string, from time.Time) (time.Time, error) {
			if !from.Equal(since) {
				t.Errorf("%s: pass %d counts from %s, want %s", row.name, len(phases)+1, from, since)
			}
			stood, trial := row.stood[len(phases)], row.trial
			if len(phases) != 0 {
				trial = nil
			}
			phases = append(phases, phase)
			since = since.Add(time.Minute)
			return since, fullTooShort(stood, trial)
		})
		if len(phases) != row.passes || len(phases) == 2 && phases[0] == phases[1] || len(r.missing) != row.missing {
			t.Errorf("%s: passes %q and missing %q, want %d and %d", row.name, phases, r.missing, row.passes, row.missing)
		}
	}
}

// TestFullStill has part 6 look at a copy whose answer never came and that the writer found stored, and no
// copy may be without a time.
func TestFullStill(t *testing.T) {
	for _, row := range []struct {
		name         string
		cold         time.Duration
		trial        int
		warm         func(back int) bool
		least, most  float64
		opened, over int
		dropped      bool
	}{
		{"a slow disk", 26 * time.Millisecond, 200, func(int) bool { return false }, 8.9, 9.1, 200, 547, false},
		{"half of the trial's blocks are warm", 26 * time.Millisecond, 200, func(back int) bool { return back < 200 && back%2 == 0 }, 8.9, 9.1, 100, 547, false},
		{"half of all blocks are warm", 12 * time.Millisecond, 200, func(back int) bool { return back%2 == 0 }, 4.4, 4.6, 100, 950, false},
		{"ten of the newest twelve are warm", 27800 * time.Microsecond, 12, func(back int) bool { return back < 10 }, 8.9, 9.1, 2, 336, false},
		{"all blocks of the trial are warm", 26 * time.Millisecond, 200, func(back int) bool { return back < 200 }, 0, 0, 0, 0, false},
		{"the machine dropped openings in the trial", 26 * time.Millisecond, 200, func(int) bool { return false }, 0, 0, 200, 0, true},
	} {
		known := map[int]bool{}
		search := func(blocks int) (took time.Duration, opened int) {
			for back := range blocks {
				if !row.warm(back) && !known[back] {
					took, opened, known[back] = took+row.cold, opened+1, true
				}
			}
			return took, opened
		}
		took, opened := search(row.trial)
		blocks, err := fullStandBlocks(row.trial, took, opened, row.dropped)
		stands, _ := search(blocks)
		if (err != nil) != (row.over == 0) || opened != row.opened || blocks != row.over || stands.Seconds() < row.least || stands.Seconds() > row.most {
			t.Errorf("%s: the trial opened %d, and the search over %d blocks took %s, %v; want %d, %d and %g to %g s", row.name, opened, blocks, stands, err, row.opened, row.over, row.least, row.most)
		}
	}
	begins := time.Now()
	for _, row := range []struct {
		name          string
		answered      bool
		stored, waits float64
		holds         bool
	}{
		{"it was stored at once, and came after 106 s", true, 0, 106, true},
		{"it was stored after 9 s, and came 97 s later", true, 9, 106, true},
		{"it was stored after 9 s, and came 99 s later", true, 9, 108, false},
		{"the same, and the writer found it stored", false, 9, 108, false},
	} {
		r, at := fullRulesRun(t), fullSeconds(begins, 5)
		r.c.Heartbeat = 90 * time.Second
		seen, copied := &fullSeen{}, []fullAppended{{session: 7, message: 40, queued: at, answered: fullSeconds(begins, 5+row.stored)}}
		if seen.found = copied; row.answered {
			seen.appends, seen.found = copied, nil
		}
		seen.lost = []fullLostText{{7, 100, 40, fullSeconds(begins, 5+row.stored)}}
		seen.received = []fullReceived{{session: 7, message: 40, number: 100, stored: fullSeconds(begins, 5+row.stored), got: fullSeconds(begins, 5+row.waits), how: "read"}}
		r.judgeLostStill("2m stands still", seen, begins, fullSeconds(begins, 60))
		if held := len(r.failed("2")) == 0; held != row.holds {
			t.Errorf("%s: a lost live text of part 6 holds: %t, want %t", row.name, held, row.holds)
		}
	}
	from := time.Now()
	for _, row := range []struct {
		late  float64
		holds bool
	}{{1, true}, {31, false}} {
		r, seen, ledger := fullStoredRun(t, from, row.late)
		stood := r.judgeStill("2m stands still", seen, ledger, fullSeconds(from, 0.5), fullSeconds(from, 8))
		if held := len(r.failed("6")) == 0; held != row.holds || stood < 8 {
			t.Errorf("a copy found %g s after the search: part 6 holds: %t, want %t; it stood still for %.1f s", row.late, held, row.holds, stood)
		}
		if r.judgeKnown("2m stands still", seen, ledger); len(r.missing) != 0 {
			t.Errorf("each copy has its time, and the run lacks %v", r.missing)
		}
		seen.found = nil
		if r.judgeKnown("2m stands still", seen, ledger); len(r.missing) != 1 {
			t.Errorf("a copy has no time, and the run lacks %v", r.missing)
		}
	}
}

// TestFullEmpty has the new copy of an empty mailbox count also where its answer never came.
func TestFullEmpty(t *testing.T) {
	from := time.Now()
	for _, row := range []struct {
		name           string
		late           float64
		newest, before uint64
		holds          bool
	}{{"found after 0.5 s", 0.5, 12, 12, true}, {"found after 3 s", 3, 12, 12, false}, {"behind another copy", 0.5, 9, 12, false}} {
		r, seen, ledger := fullStoredRun(t, from, 0)
		seen.found[0].answered = seen.found[0].queued.Add(time.Duration(row.late * float64(time.Second)))
		seen.kinds[3], r.newest[7] = "empty", row.newest
		if r.judgeEmpty("2m load", seen, ledger, []int{7}); len(r.failed("empty")) == 0 != row.holds {
			t.Errorf("%s: %+v", row.name, r.failed("empty"))
		}
	}
}

// TestFullUnread has a part that sessions come back to with little to read not pass.
func TestFullUnread(t *testing.T) {
	copies := func(count int) (numbers []uint64) {
		for i := range count {
			numbers = append(numbers, uint64(100+i))
		}
		return numbers
	}
	for _, row := range []struct {
		name             string
		part             string
		fewest           int
		oldest           uint64
		scale            float64
		failed, unjudged int
	}{
		{"40 after an hour", "3", 40, 1, 1, 0, 0},
		{"39 after an hour", "3", 39, 1, 1, 2, 0},
		{"39 after an hour in a small mailbox", "3", 39, 1, 0.1, 1, 1},
		{"116 of the long absent, 15 of them ended", "4", 116, 115, 1, 0, 0},
		{"104 of the long absent", "4", 104, 1, 1, 1, 0},
		{"116 of the long absent, 24 of them ended", "4", 116, 124, 1, 1, 0},
		{"the same in a small mailbox", "4", 116, 124, 0.1, 0, 1},
	} {
		r := fullRulesRun(t)
		r.c = fullConfigOf(row.scale, 1, 1)
		r.judgeUnread(row.part, "2m come back", []int{1, 2}, map[int][]uint64{1: copies(500), 2: copies(row.fewest)}, row.oldest)
		if failed := len(r.failed(row.part)); failed != row.failed || r.unjudged != row.unjudged {
			t.Errorf("%s: %d bounds failed and %d not judged, want %d and %d", row.name, failed, r.unjudged, row.failed, row.unjudged)
		}
	}
}

// TestFullBefore reports each disk by its own writes of the minutes before the load, and ends nothing.
func TestFullBefore(t *testing.T) {
	r, from := fullRulesRun(t), time.Now()
	probe := func(server string, writes int, took time.Duration, begins time.Time) {
		for i := range writes {
			r.currentRows().row("disk-probe", begins.Add(time.Duration(i)*200*time.Millisecond), server, int64(took))
		}
	}
	probe("n1", 1500, 2*time.Millisecond, from)
	probe("n2", 500, 90*time.Millisecond, from.Add(-2*time.Minute))
	probe("n2", 1000, 40*time.Millisecond, from)
	r.reportBefore("2m load", from, from.Add(fullBefore))
	r.currentRows().flush()
	got := ""
	if err := fullEachRow(r.rowsDir, "disk-before", func(_ string, row fullCells) {
		got += row.text("server") + " " + row.text("writes") + " " + row.text("p99_ms") + "; "
	}); err != nil {
		t.Fatal(err)
	}
	if want := "n1 1500 2.000000; n2 1000 40.000000; n3 0 ; "; got != want || len(r.missing) != 0 || len(r.failed("store")) != 0 {
		t.Errorf("the disks are %q, want %q; the run lacks %v", got, want, r.missing)
	}
}

// TestFullTaken has part 5 prove nothing where no other writer took over, or where the first one had no late
// write that the store had to refuse.
func TestFullTaken(t *testing.T) {
	woken := time.Now()
	for _, row := range []struct {
		name, other, process, reason string
		at                           time.Time
		missing                      int
	}{
		{"another took over, and a late write is refused", "writer02", "writer01", fullConditionFails, woken.Add(time.Second), 0},
		{"nobody took over", "", "writer01", fullConditionFails, woken.Add(time.Second), 1},
		{"nobody took over, and nothing is refused", "", "writer01", "another write is under way", woken.Add(time.Second), 2},
		{"only the new owner's write is refused", "writer02", "writer02", fullConditionFails, woken.Add(time.Second), 1},
		{"the write was refused before the pause ended", "writer02", "writer01", fullConditionFails, woken.Add(-time.Second), 1},
	} {
		r := fullRulesRun(t)
		rows := newFullRows(r.rowsDir, row.process)
		rows.row("refusals", row.at, "present000001", row.reason, 5, 7)
		rows.close()
		if r.judgeTaken("2m takeover", "writer01", row.other, woken); len(r.missing) != row.missing {
			t.Errorf("%s: the run lacks %v, want %d", row.name, r.missing, row.missing)
		}
	}
	c := fullConfigOf(1, 1, 1)
	if c.Look = 15 * time.Second; c.whole() {
		t.Error("a full run takes a look after 15 seconds")
	}
}

// fullRulesServer is a server on which a test answers what the program asks, or with stores one that keeps streams.
func fullRulesServer(t *testing.T, stores bool) *natsserver.Server {
	t.Helper()
	options := &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true}
	if stores {
		options.JetStream, options.StoreDir = true, t.TempDir()
	}
	server, err := natsserver.NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	go server.Start()
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
	})
	if !server.ReadyForConnections(10 * time.Second) {
		t.Fatal("the server takes no connection")
	}
	return server
}

func fullRulesConn(t *testing.T, server *natsserver.Server) *natsgo.Conn {
	t.Helper()
	nc := must(natsgo.Connect(server.ClientURL()))
	t.Cleanup(nc.Close)
	return nc
}

// TestFullReadsOn answers no receipt before a session has asked for its last page. The session asks for it all the
// same, and it is through only once every receipt is answered. Its receipts are never under way side by side.
func TestFullReadsOn(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	r := fullRulesRun(t)
	// Far longer than an answer takes, or a slow machine has the session send a receipt again.
	r.askWait, r.c.Lose, r.c.Receipts = 5*time.Second, math.MaxInt, "copy"
	const pages = 3
	var read, confirmed, underWay atomic.Int64
	last := make(chan struct{})
	must(nc.Subscribe(fullReadSubject, func(msg *natsgo.Msg) {
		n := uint64(read.Add(1))
		if n == pages {
			close(last)
		}
		_ = msg.Respond(encodePlain(fullReadAnswer{Place: 0, Texts: []fullText{{Number: 2*n - 1, Before: 2*n - 2}, {Number: 2 * n, Before: 2*n - 1}}, More: n < pages}))
	}))
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	must(nc.Subscribe(fullReceiptSubject, func(msg *natsgo.Msg) {
		var request fullReceiptRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || int64(request.Number) != confirmed.Add(1) {
			t.Errorf("receipt %d names copy %d, %v", confirmed.Load(), request.Number, err)
		}
		if n := underWay.Add(1); n != 1 {
			t.Errorf("the receipt for copy %d is one of %d under way", request.Number, n)
		}
		// The subscription hands on one message after the other, so it may not wait here itself.
		go func() {
			select {
			case <-last:
			case <-ctx.Done():
			}
			time.Sleep(20 * time.Millisecond)
			underWay.Add(-1)
			_ = msg.Respond(encodePlain(plainReceiptAnswer{After: plainMark{Seq: request.Number}}))
		}()
	}))
	s := &fullSession{run: r, name: r.c.name(7), nc: nc, had: make(chan time.Time, 1), caught: make(chan time.Time, 1)}
	finish := s.confirming(ctx)
	s.read(ctx, "connect")
	finish()
	if len(s.had) != 1 || len(s.caught) != 1 {
		t.Fatalf("after %d of %d pages and %d receipts the session has all: %t, and is through: %t", read.Load(), pages, confirmed.Load(), len(s.had) == 1, len(s.caught) == 1)
	}
	// The first receipt can have been answered as soon as the last page was asked for.
	if had, caught := <-s.had, <-s.caught; caught.Sub(had) < (2*pages-1)*20*time.Millisecond || s.confirmed != 2*pages {
		t.Errorf("the session is through %s after it had all, with copy %d confirmed", caught.Sub(had), s.confirmed)
	}
}

// TestFullCollects keeps the answer to a session's first receipt back until the session has all of its copies. What came
// meanwhile then has one receipt, and the session is through only after that.
func TestFullCollects(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	r := fullRulesRun(t)
	r.askWait, r.c.Lose, r.c.Receipts = 5*time.Second, math.MaxInt, "collect"
	s := &fullSession{run: r, name: r.c.name(7), nc: nc, had: make(chan time.Time, 1), caught: make(chan time.Time, 1)}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	first := make(chan struct{})
	pages := uint64(0)
	must(nc.Subscribe(fullReadSubject, func(msg *natsgo.Msg) {
		pages++
		n := pages
		go func() {
			if n != 1 {
				select {
				case <-first:
				case <-ctx.Done():
				}
			}
			_ = msg.Respond(encodePlain(fullReadAnswer{Texts: []fullText{{Number: 2*n - 1, Before: 2*n - 2}, {Number: 2 * n, Before: 2*n - 1}}, More: n < 3}))
		}()
	}))
	var mu sync.Mutex
	var receipts []uint64
	var answered time.Time
	must(nc.Subscribe(fullReceiptSubject, func(msg *natsgo.Msg) {
		var request fullReceiptRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Error(err)
		}
		mu.Lock()
		receipts = append(receipts, request.Number)
		n := len(receipts)
		mu.Unlock()
		if n == 1 {
			close(first)
		}
		go func() {
			for n == 1 && len(s.had) == 0 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			mu.Lock()
			answered = time.Now()
			mu.Unlock()
			_ = msg.Respond(encodePlain(plainReceiptAnswer{After: plainMark{Seq: request.Number}}))
		}()
	}))
	finish := s.confirming(ctx)
	s.read(ctx, "connect")
	finish()
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(receipts, []uint64{2, 6}) || s.confirmed != 6 {
		t.Fatalf("the receipts name the copies %d, and copy %d is confirmed", receipts, s.confirmed)
	}
	if len(s.caught) != 1 || (<-s.caught).Before(answered) {
		t.Error("the session is not through after the answer to its last receipt")
	}
}

// TestFullBehind has a session come with a stored place, get a copy or not, and go again. Its stored place may not
// lie before the one that it came with, nor before a copy whose receipt was answered.
func TestFullBehind(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	const came, copied = 90, 100
	for _, row := range []struct {
		name          string
		gone          uint64
		got, answered bool
		place         uint64
		behind        int
	}{
		{"it got a copy, and its receipt was answered", 0, true, true, copied, 0},
		{"it was let go before its receipt was answered", 0, true, false, came, 0},
		{"its receipt was answered, and the place is not stored", 0, true, true, came, 1},
		{"it got nothing", 0, false, false, came, 0},
		{"it got nothing, and its place went back", 0, false, false, came - 1, 1},
		{"it was told of a gap, and confirmed nothing", came + 5, false, false, came, 0},
	} {
		r := fullRulesRun(t)
		r.askWait, r.c.Lose = plainAskWait, math.MaxInt
		ctx, letGo := context.WithCancel(t.Context())
		read := must(nc.Subscribe(fullReadSubject, func(msg *natsgo.Msg) {
			_ = msg.Respond(encodePlain(fullReadAnswer{Place: came, Gone: row.gone}))
		}))
		receipt := must(nc.Subscribe(fullReceiptSubject, func(msg *natsgo.Msg) {
			if !row.answered {
				letGo()
				return
			}
			_ = msg.Respond(encodePlain(plainReceiptAnswer{After: plainMark{Seq: copied}}))
		}))
		s := &fullSession{run: r, name: r.c.name(7), nc: nc, had: make(chan time.Time, 1), caught: make(chan time.Time, 1)}
		finish := s.confirming(ctx)
		s.read(ctx, "connect")
		if row.got {
			s.take([]fullText{{Number: copied, Before: s.have}}, "live")
		}
		finish()
		letGo()
		if got := fullBehind(map[int]uint64{7: row.place}, map[int]*fullSession{7: s}); got != row.behind {
			t.Errorf("%s: %d places lie behind, want %d; it has %d and confirmed %d", row.name, got, row.behind, s.have, s.confirmed)
		}
		if err := errors.Join(read.Unsubscribe(), receipt.Unsubscribe()); err != nil {
			t.Fatal(err)
		}
	}
}
