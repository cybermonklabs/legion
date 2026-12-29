//go:build catchupload

package loadrun

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var fullMonitor = &http.Client{Timeout: 10 * time.Second}

// TestFullMailbox asks whether three servers carry session mail in a mailbox that is full: one copy for each
// session, a stored place, the number of its newest copy beside it, and no delete. It fills the stores, runs
// the parts of -full.parts with each setting of -full.sync, and then what -full.control breaks on purpose, also
// where the parts ended early. It fails where a bound does not hold, and at its full size also where a condition
// does not hold without which the run proves nothing, where a bound was not judged, and where neither the file of
// -full.seen nor this call shows each control. Its last lines say what it is worth.
func TestFullMailbox(t *testing.T) {
	c, err := fullConfigOfFlags()
	if err != nil {
		t.Fatal(err)
	}
	unshown, err := fullUnshown(*fullSeenFile)
	if err != nil {
		t.Fatal(err)
	}
	controls := slices.DeleteFunc(strings.Split(*fullControls, ","), func(control string) bool { return control == "" })
	r := startFullRun(t, c, artifactDir(t))
	defer r.writeReport()
	unshown = slices.DeleteFunc(unshown, func(control string) bool { return slices.Contains(controls, control) })
	if c.whole() && *fullParts != "" && len(unshown) != 0 {
		r.event("THIS RUN CANNOT END AS PASSED: -full.seen does not show the controls %s at full size, and this call does not run them", strings.Join(unshown, ", "))
	}
	r.prepareStores()
	// The faults run on the servers of the configuration too, also where no part runs before them.
	r.changeServers()
	r.openRows("start")
	for session, newest := range r.newest {
		r.currentRows().row("begin", c.name(session), newest, r.placed[session])
	}
	r.watchLinks()
	r.startWatching()
	r.catchStops()
	r.catchWriter()
	settings := strings.Split(*fullSync, ",")
	away := make([]int, c.Away+c.Long)
	for i := range away {
		away[i] = c.Present + i
	}
	if *fullParts != "" && !r.apart(func() { r.runParts(settings, away) }) {
		r.brokeOff = *r.phase.Load()
		r.event("THE PARTS END EARLY, in %q; what is broken on purpose still runs", r.brokeOff)
		r.apart(func() { r.pickUp(r.brokeOff+" and what followed", true) })
	}
	if !r.apart(func() {
		r.end()
		r.comeTogether()
		r.judgeEveryStore()
		r.judgeAllAlerts()
	}) {
		r.noResult("nobody compared the stores and counted the alerts at the end")
	}
	r.writeReport()
	for _, control := range controls {
		if !r.apart(func() { r.runControl(control, settings[0], away) }) {
			r.event("the control %s ended early, so nothing says that it is seen", control)
			r.showControl(control, fullShownUnseen, "where it ended early")
			r.apart(func() { r.pickUp("control "+control, false) })
		}
		r.writeReport()
	}
	files := []string{*fullSeenFile}
	if len(controls) != 0 {
		files = append(files, r.artifact(fullShownFile))
	}
	if unshown, err = fullUnshown(files...); err != nil {
		t.Fatal(err)
	}
	r.finish(unshown)
}

// runParts runs the parts of -full.parts, on the stores as the preparation left them.
func (r *fullRun) runParts(settings []string, away []int) {
	r.t.Helper()
	parts := strings.Split(*fullParts, ",")
	runs := func(part string) bool { return slices.Contains(parts, part) }
	for i, setting := range settings {
		empties := make([]int, r.c.Empty/2)
		for k := range empties {
			empties[k] = r.c.Present + r.c.Away + r.c.Long + i*len(empties) + k
		}
		returning := away
		if i != 0 && runs("away") {
			// Every third one, so that those with many copies are among them.
			returning = nil
			for k := 0; k < len(away); k += 3 {
				returning = append(returning, away[len(away)-1-k])
			}
			r.setBack(returning)
		}
		r.begin(setting, setting, "", empties)
		if runs("load") {
			r.partLoad(empties)
			r.rebase()
		}
		if runs(fullSlow) {
			r.partSlow()
			r.rebase()
		}
		if runs("takeover") {
			r.partTakeover()
			r.rebase()
		}
		if runs("still") {
			r.partStill()
			r.rebase()
		}
		if runs("stop") {
			r.partStops()
		}
		if runs("kill") {
			r.partStop(r.label+" server is killed", true)
			r.rebase()
		}
		if runs("away") {
			r.partAway(returning)
		}
	}
	// Once every present session has 40 fresh copies none has an old last one, so this comes last.
	if runs("back") {
		if *fullBacks != "" {
			procs := r.c.ServerProcs
			for i, form := range strings.Split(*fullBacks, ",") {
				ways := strings.Split(form, "+")
				r.c.Receipts, r.c.ServerProcs, r.quiet = ways[0], procs, 0
				r.even = 0
				if slices.Contains(ways, "even") {
					r.even = 200 * time.Second
				}
				r.c.KillReader, r.c.StopEarly, r.c.CutOldest, r.c.FarAway = slices.Contains(ways, "kill"), slices.Contains(ways, "stops"), slices.Contains(ways, "cut"), slices.Contains(ways, "far")
				r.c.ServerLate = slices.Contains(ways, "late")
				if r.c.OldNear = *fullNearest; r.c.FarAway {
					if r.c.StopEarly || r.c.CutOldest {
						r.t.Fatalf("-full.backs %s: with +stops or +cut the border of +far does not lie between the two mails", form)
					}
					// The mailbox grows while they return, so the border lies near the older end of the far ones' mail.
					r.c.OldNear = r.c.Present*r.c.Outage + fullFar*(fullFarCopies-100)
				}
				if slices.Contains(ways, "quiet") {
					r.quiet = time.Minute
				}
				if slices.Contains(ways, "wide") {
					r.c.ServerProcs = 4
				}
				r.changeServers()
				r.lateJudge = fullLateState{}
				for attempt := 1; ; attempt++ {
					label := fmt.Sprintf("%s %d %s", settings[0], i+1, strings.Join(ways, " "))
					if attempt > 1 {
						label += fmt.Sprintf(" attempt %d", attempt)
					}
					r.begin(label, settings[0], "", nil)
					if form == fullWriting {
						r.partWriting()
						break
					}
					r.partBack()
					if !r.repeatLargeLate() {
						break
					}
				}
			}
			return
		}
		for i := range settings {
			setting := settings[len(settings)-1-i]
			if i != 0 {
				r.begin(setting+" again", setting, "", nil)
			}
			r.partBack()
		}
	}
}

// apart runs one piece of the run so that an error in it ends that piece alone, and says whether it came to its end.
func (r *fullRun) apart(piece func()) (whole bool) {
	over := make(chan struct{})
	go func() {
		defer close(over)
		defer func() {
			if err := recover(); err != nil {
				r.t.Errorf("%v\n%s", err, debug.Stack())
			}
		}()
		piece()
		whole = true
	}()
	<-over
	return whole
}

// pickUp has the run go on after a piece that ended early, in the middle of what it did: a writer that stands still
// goes on, n1 comes back, the writer stores what it still owes, and the ledger begins anew behind that. What is
// wrong until there counts where judged says so.
func (r *fullRun) pickUp(label string, judged bool) {
	r.t.Helper()
	if len(r.writers) == 0 {
		return
	}
	for _, writer := range r.writers {
		_ = writer.send(syscall.SIGCONT)
	}
	comparing := r.comparing
	r.comparing = comparing || !judged
	defer func() { r.comparing = comparing }()
	r.comeTogether()
	r.judgeFaults("store", label, r.settled("store", label, false))
	r.end()
	r.rebase()
}

// TestFullStores prepares the stores alone, and judges whether they are those that the run asks for.
func TestFullStores(t *testing.T) {
	c, err := fullConfigOfFlags()
	if err != nil {
		t.Fatal(err)
	}
	r := startFullRun(t, c, artifactDir(t))
	defer r.writeReport()
	r.prepareStores()
	r.finish(nil)
}

func (r *fullRun) prepareStores() {
	r.t.Helper()
	r.refuseBatches()
	r.fill()
	r.ageStores()
}

func (r *fullRun) judgeEveryStore() {
	for _, stream := range []string{plainMail, plainMessages, plainPosition, fullFanout} {
		r.judgeEachServerOf("store", "at the end", stream, stream)
	}
}

// fullNumbers is what differs between the words of the same bound in two runs.
var fullNumbers = regexp.MustCompile(`[0-9]+(\.[0-9]+)?`)

// fullSeenBy is what has to see each planted fault: the part, and the words of its bound.
var fullSeenBy = map[string]struct {
	part  string
	words []string
}{
	"search":    {"2", []string{"requests that search the mailbox by subject"}},
	"hold":      {"1", []string{"a copy's write", "the way from the store"}},
	"number":    {"2", []string{"longest wait for one whose number was held back on purpose"}},
	"pace":      {"4", []string{"time until each of"}},
	"condition": {"5", []string{"copies that stand twice", "copies out of order"}},
	"message":   {"5", []string{"copies that stand twice"}},
}

// runControl breaks one thing on purpose and runs the part that has to see it. Its bounds are written down
// and not judged; the run fails where none of those that have to see the fault does.
func (r *fullRun) runControl(name, setting string, away []int) {
	r.t.Helper()
	seenBy := fullSeenBy[name]
	config := r.c
	r.control, r.comparing = "control "+name+": ", true
	defer func() {
		r.c, r.control, r.comparing, r.askWait, r.stopAfter = config, "", false, plainAskWait, 0
	}()
	first := len(r.checks)
	began := time.Now()
	r.c.Steady, r.c.Busy, r.c.After = min(r.c.Steady, 3*time.Minute), min(r.c.Busy, time.Minute), min(r.c.After, time.Minute)
	switch name {
	case "search":
		r.begin("control "+name, setting, name, nil)
		r.partLoad(nil)
	case "hold":
		r.begin("control "+name, setting, "", nil)
		r.c.Steady = max(r.c.Steady, 2*time.Minute)
		hold := time.AfterFunc(r.c.Passes+r.c.Steady/4, func() {
			for _, writer := range r.writers {
				if _, err := r.tell(writer, fullOrder{Do: "hold", For: time.Minute}); err != nil {
					r.event("%s does not take the order to hold back its copies: %v", writer.name, err)
				}
			}
		})
		defer hold.Stop()
		r.partLoad(nil)
	case "number":
		// So many texts are lost that some of the one in ten are the last ones of a quiet session.
		r.c.Lose = 20
		r.begin("control "+name, setting, name, nil)
		r.partLoad(nil)
	case "pace":
		r.end()
		r.setBack(away)
		// Each read waits for as long as it takes, since the replica answers it only at its end.
		r.askWait, r.stopAfter = 10*time.Minute, r.c.Look
		r.begin("control "+name, setting, name, nil)
		r.partAway(away)
	case "condition", "message":
		r.begin("control "+name, setting, name, nil)
		r.partTakeover()
	}
	r.end()
	r.rebase()
	failed, beside := r.sees(name, setting, first)
	r.event("control %s ran for %s; part %s sees it by %d bounds %s: %s", name, time.Since(began).Round(time.Second), seenBy.part, len(failed), beside, strings.Join(failed, "; "))
	r.showControl(name, r.verdictOf(name, len(failed) != 0), beside)
}

// showControl keeps what the control name has shown, for this run and for one that gets the file with -full.seen.
func (r *fullRun) showControl(name, verdict, beside string) {
	r.t.Helper()
	part := fullSeenBy[name].part
	if verdict == fullShownUnseen {
		r.unseen = append(r.unseen, name)
		r.t.Errorf("the control %s is not seen by part %s", name, part)
	}
	if err := fullShow(r.artifacts, fullShown{name, verdict, r.c.whole()}); err != nil {
		r.t.Error(err)
	}
	fmt.Printf("FULL_CONTROL %s %s by part %s, %s\n", name, strings.ToUpper(verdict), part, beside)
}

// The verdicts on a control. Only the full size has enough blocks for the reads without a pace to miss the 40
// minutes.
const (
	fullShownSeen     = "seen"
	fullShownUnseen   = "not seen"
	fullShownUnjudged = "not judged at this size"
)

func (r *fullRun) verdictOf(name string, seen bool) string {
	switch {
	case seen:
		return fullShownSeen
	case name == "pace" && !r.c.whole():
		r.missingMu.Lock()
		r.unjudged++
		r.missingMu.Unlock()
		return fullShownUnjudged
	}
	return fullShownUnseen
}

// fullShown is what one control has shown, and whether at its full size.
type fullShown struct {
	control, verdict string
	whole            bool
}

const fullShownFile = "controls.tsv"

// fullShow adds shown to the file that a full run reads with -full.seen.
func fullShow(dir string, shown fullShown) error {
	name := filepath.Join(dir, fullShownFile)
	header := ""
	if _, err := os.Stat(name); errors.Is(err, os.ErrNotExist) {
		header = "control\tverdict\tfull_size\n"
	}
	file, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "%s%s\t%s\t%t\n", header, shown.control, shown.verdict, shown.whole)
	return errors.Join(err, file.Close())
}

// fullUnshown is the controls that the files names do not show at full size. The last row of a control counts.
func fullUnshown(names ...string) (unshown []string, err error) {
	shown := map[string]bool{}
	for _, name := range names {
		if name == "" {
			continue
		}
		if err := fullEachRowOf(name, func(row fullCells) {
			shown[row.text("control")] = row.text("full_size") == "true" && row.text("verdict") == fullShownSeen
		}); err != nil {
			return nil, err
		}
	}
	for _, control := range strings.Split(fullAllControls, ",") {
		if !shown[control] {
			unshown = append(unshown, control)
		}
	}
	return unshown, nil
}

// sees is the bounds that see the control name, whose own begin at first, and what they were compared with.
func (r *fullRun) sees(name, setting string, first int) (failed []string, beside string) {
	seenBy := fullSeenBy[name]
	sound := map[string]bool{}
	for _, check := range r.checks[:first] {
		if what, ok := strings.CutPrefix(check.What, setting+" "); ok && check.Question == seenBy.part {
			key := fullNumbers.ReplaceAllString(what, "N")
			held, ok := sound[key]
			sound[key] = check.Pass && (held || !ok)
		}
	}
	beside = "with no sound run of the part beside it"
	if len(sound) != 0 {
		beside = "where the sound run of the part held"
	}
	for _, check := range r.checks[first:] {
		if check.Pass || check.Question != r.question(seenBy.part) {
			continue
		}
		// What the sound run of this size does not hold either says nothing of the control.
		if held, ok := sound[fullNumbers.ReplaceAllString(strings.TrimPrefix(check.What, r.label+" "), "N")]; ok && !held {
			continue
		}
		if slices.ContainsFunc(seenBy.words, func(words string) bool { return strings.Contains(check.What, words) }) {
			failed = append(failed, fmt.Sprintf("%s: %.3f %s against %g", check.What, check.Got, check.Unit, check.Limit))
		}
	}
	return failed, beside
}

// writeReport writes every bound and every event so far beside the rows.
func (r *fullRun) writeReport() {
	if err := r.writeRows("bounds.tsv", "question\twhat\tgot\tlimit\tunit\tjudged\theld", func(row func(string, ...any)) {
		for _, check := range r.checks {
			row("%s\t%s\t%.6f\t%g\t%s\t%t\t%t", check.Question, check.What, check.Got, check.Limit, check.Unit, check.Judged, check.Pass)
		}
	}); err != nil {
		r.t.Errorf("write the bounds: %v", err)
	}
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	if err := r.writeRows("events.tsv", "at\twhat", func(row func(string, ...any)) {
		for _, event := range r.events {
			row("%d\t%s", event.At.UnixNano(), event.What)
		}
	}); err != nil {
		r.t.Errorf("write the events: %v", err)
	}
}

// finish fails the test for each bound that did not hold and each condition without which the run proves
// nothing, and says what the run is worth. unshown is the controls that no call has shown at full size.
func (r *fullRun) finish(unshown []string) {
	r.t.Helper()
	judged, broken, twice := r.count()
	r.requireBounds()
	for _, reason := range r.missing {
		r.t.Errorf("no result: %s", reason)
	}
	fmt.Printf("FULL_BOUNDS %d judged, %d did not hold, %d NOT JUDGED at this size\n", judged, broken, r.unjudged)
	text, sound := r.worth(*fullParts, *fullSync, *fullControls, unshown, judged, broken, twice)
	fmt.Println("FULL_RESULT " + text)
	if !sound {
		r.t.Error(text)
	}
}

// count is how many bounds are judged, how many of them did not hold, and how many lie near their limit. It leaves
// out those of a part without a result.
func (r *fullRun) count() (judged, broken, twice int) {
	void := r.void()
	for _, check := range r.checks {
		if !check.Judged || slices.Contains(void, check.Question) {
			continue
		}
		judged++
		if !check.Pass {
			broken++
		}
		measured := check.Unit == "s" || check.Unit == "CPUs" || check.Unit == "GiB"
		if measured && !check.Once && check.Got > 0.8*check.Limit && check.Got < 1.2*check.Limit {
			twice++
			fmt.Printf("FULL_TWICE %s: %s: %.3f %s lies within a fifth of its bound of %g, so this has to run twice\n", check.Question, check.What, check.Got, check.Unit, check.Limit)
		}
	}
	return judged, broken, twice
}

// void is the parts without a result: those that have to see a planted fault which this call did not show.
func (r *fullRun) void() (parts []string) {
	for _, control := range r.unseen {
		if part := fullSeenBy[control].part; !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	return parts
}

// worth says what the run proves. One at full size is sound only with every part, every setting, every bound
// and every control shown, or where it runs all controls and nothing else.
func (r *fullRun) worth(parts, settings, controls string, unshown []string, judged, broken, twice int) (text string, sound bool) {
	switch {
	case r.brokeOff != "":
		return fmt.Sprintf("none for the whole: the parts ended early, in %q, and until then %d of %d bounds did not hold; %s", r.brokeOff, broken, judged,
			strings.Join(append([]string{fmt.Sprintf("not seen are the controls %q", r.unseen)}, r.missing...), "; ")), false
	case len(r.missing) != 0:
		return "none: " + strings.Join(r.missing, "; "), false
	case !r.c.whole():
		return fmt.Sprintf("none about production: this run has %g of the size, %g of the time and %g of the rate, and did not judge %d bounds", r.c.Scale, r.c.Time, r.c.Rate, r.unjudged), true
	case parts == "" && len(r.unseen) != 0:
		return "none: not seen are the controls " + strings.Join(r.unseen, ", "), false
	case parts == "" && !fullHasAll(controls, fullAllControls):
		return fmt.Sprintf("none: of the controls %s this call ran only %q", fullAllControls, controls), false
	case parts == "":
		return "none about the form: this call ran the controls alone, and each did what it has to; give its " + fullShownFile + " to the run with -full.seen", true
	case len(r.unseen) != 0:
		return fmt.Sprintf("none for part %s, since this call did not show the controls %s: of the bounds of the other parts %d of %d did not hold", strings.Join(r.void(), " and "), strings.Join(r.unseen, ", "), broken, judged), false
	case !fullHasAll(parts, fullAllParts) || !fullHasAll(settings, fullAllSettings):
		return fmt.Sprintf("none for the whole: this run has the parts %s with the settings %s, and %d of %d bounds did not hold", parts, settings, broken, judged), false
	case broken != 0:
		return fmt.Sprintf("it does not hold: %d of %d bounds", broken, judged), false
	case len(unshown) != 0:
		return fmt.Sprintf("NOT PASSED: %d bounds hold, but no call has shown the controls %s at full size", judged, strings.Join(unshown, ", ")), false
	default:
		text = fmt.Sprintf("it holds: %d bounds, and each control was seen", judged)
		if twice != 0 {
			text += fmt.Sprintf("; %d of them lie within a fifth of their limit and have to run twice before that counts", twice)
		}
		return text, true
	}
}
