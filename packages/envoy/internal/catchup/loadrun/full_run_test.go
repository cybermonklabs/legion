//go:build catchupload

package loadrun

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var fullMonitor = &http.Client{Timeout: 10 * time.Second}

// TestFullMailbox asks whether three servers carry session mail in a mailbox that is full: one copy for each
// session, a stored place, the number of its newest copy beside it, and no delete. It fills the stores, runs
// the parts of -full.parts with each setting of -full.sync, and then what -full.control breaks on purpose.
// It fails where a bound does not hold, and at its full size also where a condition does not hold without
// which the run proves nothing, where a bound was not judged, and where the file of -full.seen does not
// show each control. Its last lines say what it is worth.
func TestFullMailbox(t *testing.T) {
	c, err := fullConfigOfFlags()
	if err != nil {
		t.Fatal(err)
	}
	unshown, err := fullUnshown(*fullSeenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := startFullRun(t, c, artifactDir(t))
	defer r.writeReport()
	if c.whole() && *fullParts != "" && len(unshown) != 0 {
		r.event("THIS RUN CANNOT END AS PASSED: -full.seen does not show the controls %s at full size", strings.Join(unshown, ", "))
	}
	r.prepareStores()
	r.openRows("start")
	for session, newest := range r.newest {
		r.currentRows().row("begin", c.name(session), newest, r.placed[session])
	}
	r.watchLinks()
	r.startWatching()
	r.catchStops()
	r.catchWriter()
	settings := strings.Split(*fullSync, ",")
	parts := strings.Split(*fullParts, ",")
	runs := func(part string) bool { return slices.Contains(parts, part) }
	away := make([]int, c.Away+c.Long)
	for i := range away {
		away[i] = c.Present + i
	}
	for i, setting := range settings {
		if *fullParts == "" {
			break
		}
		empties := make([]int, c.Empty/2)
		for k := range empties {
			empties[k] = c.Present + c.Away + c.Long + i*len(empties) + k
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
		if runs("takeover") {
			r.partTakeover()
			r.rebase()
		}
		if runs("still") {
			r.partStill()
			r.rebase()
		}
		if runs("stop") {
			r.partStop(false)
			r.rebase()
		}
		if runs("kill") {
			r.partStop(true)
			r.rebase()
		}
		if runs("away") {
			r.partAway(returning)
		}
	}
	// Once every present session has 40 fresh copies none has an old last one, so this comes last.
	if runs("back") {
		for i := range settings {
			setting := settings[len(settings)-1-i]
			if i != 0 {
				r.begin(setting+" again", setting, "", nil)
			}
			r.partBack()
		}
	}
	r.end()
	r.judgeEveryStore()
	r.judgeAllAlerts()
	r.writeReport()
	for _, control := range strings.Split(*fullControls, ",") {
		if control != "" {
			r.runControl(control, settings[0], away)
		}
	}
	r.finish(unshown)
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
	"first":     {"5", []string{"copies that stand twice", "copies that do not name the one before them"}},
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
		time.AfterFunc(r.c.Passes+r.c.Steady/4, func() {
			for _, writer := range r.writers {
				if _, err := r.tell(writer, fullOrder{Do: "hold", For: time.Minute}); err != nil {
					r.event("%s does not take the order to hold back its batches: %v", writer.name, err)
				}
			}
		})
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
	case "first":
		r.c.Guard = fullGuardFirst
		r.begin("control "+name, setting, "", nil)
		r.partTakeover()
	}
	r.end()
	r.rebase()
	failed, beside := r.sees(name, setting, first)
	r.event("control %s ran for %s; part %s sees it by %d bounds %s: %s", name, time.Since(began).Round(time.Second), seenBy.part, len(failed), beside, strings.Join(failed, "; "))
	verdict := r.verdictOf(name, len(failed) != 0)
	if verdict == fullShownUnseen {
		r.unseen = append(r.unseen, name)
		r.t.Errorf("the control %s is not seen by part %s", name, seenBy.part)
	}
	if err := fullShow(r.artifacts, fullShown{name, verdict, config.whole()}); err != nil {
		r.t.Error(err)
	}
	fmt.Printf("FULL_CONTROL %s %s by part %s, %s\n", name, strings.ToUpper(verdict), seenBy.part, beside)
}

// The verdicts on a control. Only the full size has enough blocks for the reads without a pace to miss the 40
// minutes, and the condition on the first copy of a batch alone is reported and need not be seen.
const (
	fullShownSeen     = "seen"
	fullShownUnseen   = "not seen"
	fullShownUnjudged = "not judged at this size"
	fullShownReported = "not seen, which it need not be,"
)

func (r *fullRun) verdictOf(name string, seen bool) string {
	switch {
	case seen:
		return fullShownSeen
	case name == "first":
		return fullShownReported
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

// fullUnshown is the controls that the file name does not show at full size. The last row of a control
// counts.
func fullUnshown(name string) (unshown []string, err error) {
	shown := map[string]bool{}
	if name != "" {
		if err := fullEachRowOf(name, func(row fullCells) {
			control, verdict := row.text("control"), row.text("verdict")
			shown[control] = row.text("full_size") == "true" && (verdict == fullShownSeen || control == "first" && verdict == fullShownReported)
		}); err != nil {
			return nil, err
		}
	}
	for _, control := range append(strings.Split(fullAllControls, ","), fullBatchControl) {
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
	judged, broken, twice := 0, 0, 0
	for _, check := range r.checks {
		if !check.Judged {
			continue
		}
		judged++
		if !check.Pass {
			broken++
		}
		measured := check.Unit == "s" || check.Unit == "CPUs" || check.Unit == "GiB"
		if measured && check.Got > 0.8*check.Limit && check.Got < 1.2*check.Limit {
			twice++
			fmt.Printf("FULL_TWICE %s: %s: %.3f %s lies within a fifth of its bound of %g, so this has to run twice\n", check.Question, check.What, check.Got, check.Unit, check.Limit)
		}
	}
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

// worth says what the run proves. One at full size is sound only with every part, every setting, every bound
// and every control shown, or where it runs all controls and nothing else.
func (r *fullRun) worth(parts, settings, controls string, unshown []string, judged, broken, twice int) (text string, sound bool) {
	switch {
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
