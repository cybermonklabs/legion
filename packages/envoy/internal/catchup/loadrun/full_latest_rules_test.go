//go:build catchupload

package loadrun

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// TestFullStandsAfterMark has a writer store a copy (s), decide one (d) and renew its mark (m) after the order to stand still
// with one copy stored and two decided. It renewed its mark once before the order too.
func TestFullStandsAfterMark(t *testing.T) {
	for _, row := range []struct {
		name      string
		afterMark bool
		steps     string
		at        int
	}{
		{"no renewal to wait for", false, "sddmd", 3},
		{"the renewal comes after the copies", true, "sddmmd", 4},
		{"the renewal comes before the copies", true, "msddmd", 4},
		{"the renewal comes between the copies", true, "sdmdmd", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				w := &fullWriter{rows: newFullRows(dir, "rules")}
				stood := 0
				w.halt = func() { stood++ }
				began := time.Now()
				renewed := began
				w.marked(began)
				w.order(encodePlain(fullOrder{Do: "arm", Stored: 1, Decided: 2, AfterMark: row.afterMark}))
				var last time.Time
				for i, step := range row.steps {
					time.Sleep(time.Millisecond)
					switch step {
					case 's':
						w.storedCopy()
					case 'd':
						go w.decided()
					case 'm':
						renewed = time.Now()
						w.marked(renewed)
					}
					synctest.Wait()
					if i+1 == row.at {
						last = renewed
					}
					if want := map[bool]int{true: 1}[i+1 >= row.at]; stood != want {
						t.Errorf("after %q the writer stood still %d times, want %d", row.steps[:i+1], stood, want)
					}
				}
				w.rows.close()
				rows := 0
				if err := fullEachRow(dir, "stands", func(_ string, row fullCells) {
					rows++
					if got := row.time("marked"); !got.Equal(last) {
						t.Errorf("the mark was sent %s after the order's time, want %s", got.Sub(began), last.Sub(began))
					}
				}); err != nil || rows != 1 {
					t.Errorf("%d rows say that it stood still, want 1: %v", rows, err)
				}
			})
		})
	}
}

func TestFullNextMark(t *testing.T) {
	last := time.Unix(1_000_000, 0)
	for after, want := range map[float64]float64{-1: 0, 0: 0, 0.5: 2, 2: 2, 2.1: 4, 9: 10} {
		if got := fullNextMark(last, 2*time.Second, fullSeconds(last, after)); !got.Equal(fullSeconds(last, want)) {
			t.Errorf("the first renewal from %g s on comes after %s, want %g s", after, got.Sub(last), want)
		}
	}
}

func TestFullJudgeBegin(t *testing.T) {
	for _, row := range []struct {
		name       string
		latest     bool
		age, began float64
		missing    int
	}{
		{"by chance", false, 1.4, 5.6, 0},
		{"as late as it can", true, 0.05, 7.95, 0},
		{"the mark was old", true, 1.4, 6.6, 1},
		{"the later writer looked right after the renewal", true, 0.05, 7.05, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.c.Latest = row.latest
			stood := time.Now()
			owner, other := newFullRows(r.rowsDir, "writer01"), newFullRows(r.rowsDir, "writer02")
			owner.row("stands", fullSeconds(stood, -9), 1, 1, fullSeconds(stood, -10))
			owner.row("stands", fullSeconds(stood, -0.04), 1, 1, fullSeconds(stood, -row.age))
			owner.row("takeovers", fullSeconds(stood, 1), "owns every slice", "0.500000", 0, 0)
			other.row("takeovers", fullSeconds(stood, -5), "owns every slice", "0.600000", 0, 0)
			for _, owns := range []float64{1.3, 2.3} {
				other.row("takeovers", fullSeconds(stood, row.began+owns), "owns every slice", fmt.Sprintf("%.6f", owns), 0, 0)
			}
			owner.close()
			other.close()
			r.judgeBegin("rules", fullStill{owner: "writer01", stood: stood})
			if len(r.missing) != row.missing {
				t.Errorf("without a result are %q, want %d", r.missing, row.missing)
			}
			for i, want := range []float64{row.age, row.began, 1.3} {
				if got := r.checks[i].Got; got < want-1e-3 || got > want+1e-3 {
					t.Errorf("%s: %g, want %g", r.checks[i].What, got, want)
				}
			}
		})
	}
}
