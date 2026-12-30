package daemon

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type missedOrderLog struct {
	sync.Mutex
	name string
	file *os.File
}

var missedOrderStates, missedOrderDifferences = &missedOrderLog{name: "HIST_OUT"}, &missedOrderLog{name: "HIST_DIFF"}

func (l *missedOrderLog) write(t *testing.T, row any) {
	t.Helper()
	path := os.Getenv(l.name)
	if path == "" {
		return
	}
	l.Lock()
	defer l.Unlock()
	if l.file == nil {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		l.file = file
	}
	if err := json.NewEncoder(l.file).Encode(row); err != nil {
		t.Fatal(err)
	}
}

func recordMissedOrder(t *testing.T, order, state string) {
	t.Helper()
	if order == "each event delivered in order" {
		missedOrderStates.write(t, []string{t.Name(), state})
	}
}

func recordMissedDifference(t *testing.T, step, got, want, atStop string) {
	t.Helper()
	if got == want {
		return
	}
	missedOrderDifferences.write(t, map[string]string{"name": t.Name(), "step": step, "got": got, "want": want, "at_stop": atStop})
}

func recordMissedNext(t *testing.T, next, got, want string) {
	t.Helper()
	step := "next alike"
	if got != want {
		step = "next differs"
	}
	missedOrderDifferences.write(t, map[string]string{"name": t.Name(), "step": step, "next": next, "got": got, "want": want})
}

func recordMissedPanic(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			missedOrderDifferences.write(t, map[string]string{"name": t.Name(), "step": "failed"})
		}
	})
}

func histNumber(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

func inOrderOnly() bool { return os.Getenv("HIST_INORDER") != "" }

func TestHistories(t *testing.T) {
	t.Parallel()
	sets := map[string]missedSet{"short": missedShortSet, "core": missedCoreSet, "period": missedPeriodSet, "hidden": missedHiddenSet, "wide": missedWideSet,
		"long": {least: 5, most: 5, kinds: missedPeriodSet.kinds}}
	var all []missedOrderCase
	seen := map[string]bool{}
	for _, name := range strings.Fields(os.Getenv("HIST_SETS")) {
		set, ok := sets[name]
		if !ok {
			t.Fatalf("no set %q", name)
		}
		if most := histNumber("HIST_MOST", 0); most != 0 {
			set.most = min(set.most, most)
		}
		built := set.histories()
		println("HISTSET", name, len(built))
		for _, tc := range built {
			if !seen[tc.name] {
				seen[tc.name] = true
				all = append(all, tc)
			}
		}
	}
	only := strings.Split(os.Getenv("HIST_ONLY"), "|")
	if only[0] != "" {
		all = slices.DeleteFunc(all, func(tc missedOrderCase) bool { return !slices.Contains(only, tc.name) })
		if len(all) != len(only) {
			t.Fatalf("%d of the %d named histories are built", len(all), len(only))
		}
	}
	if match := os.Getenv("HIST_MATCH"); match != "" {
		pattern := regexp.MustCompile(match)
		all = slices.DeleteFunc(all, func(tc missedOrderCase) bool { return !pattern.MatchString(tc.name) })
	}
	if size := histNumber("HIST_SAMPLE", 0); size != 0 {
		all = missedSample(all, size)
	}
	part, parts := histNumber("HIST_PART", 0), histNumber("HIST_PARTS", 1)
	var chosen []missedOrderCase
	for i, tc := range all {
		if i%parts == part {
			chosen = append(chosen, tc)
		}
	}
	begun := time.Now()
	t.Cleanup(func() { println("HISTTOOK", part, len(chosen), time.Since(begun).String()) })
	println("HISTORIES", len(all), "chosen", len(chosen))
	requireEachOrderSettlesAlike(t, chosen)
}

var missedWideSet = missedSet{least: 2, most: 2, everyTail: true}
