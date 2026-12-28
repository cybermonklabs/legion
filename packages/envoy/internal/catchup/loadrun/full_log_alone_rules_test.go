//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestFullLevelFrom looks twice a second at two followers that lack what the case says, second by second, and the last
// number from then on.
func TestFullLevelFrom(t *testing.T) {
	const gone = -1
	for _, row := range []struct {
		name   string
		n2, n3 []int
		want   float64
	}{
		{"both are level at once", []int{0}, []int{fullLevel}, 0},
		{"one catches up later", []int{0}, []int{900, 400, 0}, 2},
		{"one falls behind again", []int{0, 0, 0, 900, 0}, []int{0}, 4},
		{"one is gone for a moment", []int{0, 0, gone, 0}, []int{0}, 3},
		{"one never catches up", []int{fullLevel + 1}, []int{0}, -1},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			ctx, stop := context.WithTimeout(t.Context(), time.Minute)
			defer stop()
			since := fullLevelFrom(ctx, func() (fullLogLook, error) {
				look := fullLogLook{at: time.Now(), behind: map[string]uint64{}}
				for server, lacks := range map[string][]int{"n2": row.n2, "n3": row.n3} {
					now := lacks[min(int(time.Since(began).Seconds()), len(lacks)-1)]
					if now == gone {
						return look, errors.New("no server leads the log")
					}
					look.behind[server] = uint64(now)
				}
				return look, nil
			})
			got := -1.0
			if !since.IsZero() {
				got = between(began, since)
			}
			if got != row.want {
				t.Errorf("%s: both count as level from %g s on, want %g", row.name, got, row.want)
			}
		})
	}
}

// TestFullJudgeSends gives the judge 200 messages of a part that wait 0.05 s, but those that the case says, and one from
// before it and one from after it that wait for long.
func TestFullJudgeSends(t *testing.T) {
	from := time.Now()
	for _, row := range []struct {
		name    string
		slow    int
		refused int
		broken  int
		late    float64
	}{
		{"all are quick", 0, 0, 0, 0},
		{"two of 200 wait long", 2, 0, 0, 2},
		{"three of 200 wait long", 3, 0, 1, 3},
		{"two are refused", 0, 2, 0, 0},
		{"three are refused", 0, 3, 1, 0},
		{"all are refused", 0, 200, 1, 0},
	} {
		r := fullRulesRun(t)
		add := func(due, took float64, refusal string) {
			r.currentRows().row("sends", fullSeconds(from, due), fullSeconds(from, due+took), refusal)
		}
		add(-1, 50, "")
		add(21, 50, "")
		for i := range 200 {
			switch due := float64(i) / 10; {
			case i >= 200-row.slow:
				add(due, 1.5, "")
			case i < row.refused:
				add(due, 0.01, "too many messages wait")
			default:
				add(due, 0.05, "")
			}
		}
		r.currentRows().flush()
		r.judgeSends(fullAlonePart{"rules", from, fullSeconds(from, 20)}, r.sends(), true)
		if broken := r.failed(fullAlone); len(broken) != row.broken {
			t.Errorf("%s: %d bounds do not hold: %+v", row.name, len(broken), broken)
		}
		for what, want := range map[string]float64{"messages that came": 10, "of 200, that the log refused": float64(row.refused), "of 200, that had no answer yet": row.late} {
			i := slices.IndexFunc(r.checks, func(check plainCheck) bool { return strings.Contains(check.What, what) })
			if i < 0 || r.checks[i].Got != want {
				t.Errorf("%s: %q is not %g: %+v", row.name, what, want, r.checks)
			}
		}
	}
}

// TestFullReportBehind has the log grow by 400 entries a second, of which n2 stores 300 and n3 all.
func TestFullReportBehind(t *testing.T) {
	from := time.Now()
	r := fullRulesRun(t)
	var looks []fullLogLook
	for i := range 2*20 + 1 {
		at := float64(i) / 2
		looks = append(looks, fullLogLook{fullSeconds(from, at), 1000 + uint64(400*at), map[string]uint64{"n2": 50 + uint64(100*at), "n3": 0}})
	}
	r.reportBehind(fullAlonePart{"rules", from, fullSeconds(from, 20)}, looks)
	got := map[string]float64{}
	for _, check := range r.checks {
		got[strings.TrimPrefix(check.What, "rules: ")] = check.Got
	}
	for what, want := range map[string]float64{
		"new entries of the log": 400, "entries that n2 stored": 300, "entries that n3 stored": 400, "entries that n2 lacks at the end": 2050,
		"entries that n3 lacks at the end": 0, "time that n2 needs for these at its rate": 2050. / 300,
	} {
		if value, ok := got[what]; !ok || value < want-1e-6 || value > want+1e-6 {
			t.Errorf("%s: %g, want %g", what, value, want)
		}
	}
	if len(r.missing) != 0 {
		t.Errorf("without a result are %q", r.missing)
	}
	if r.reportBehind(fullAlonePart{"unseen", fullSeconds(from, 60), fullSeconds(from, 80)}, looks); len(r.missing) != 1 {
		t.Errorf("a part that nobody looked at gives %q", r.missing)
	}
}

// TestFullLoadsOfLog names the loads of the first run of the log alone and those of the part slow, and lists that no run
// can have.
func TestFullLoadsOfLog(t *testing.T) {
	c := fullConfigOf(1, 1, 1)
	for names, want := range map[string][]fullAloneLoad{
		"steady,busiest,after": {{"steady", 5 * time.Minute, 270}, {"busiest", 2 * time.Minute, 700}, {"after", fullCatchUp, 240}},
		"busiest,rest":         {{"busiest", 2 * time.Minute, 700}, {"rest", 3*time.Minute + 44*time.Second, 270}},
		"busiest":              {{"busiest", 2 * time.Minute, 700}},
		"after,busiest":        nil,
		"busiest,":             nil,
		"quiet":                nil,
	} {
		got, err := c.loadsOfLog(names)
		if !slices.Equal(got, want) || (err == nil) != (want != nil) {
			t.Errorf("%q gives %v, %v, want %v", names, got, err, want)
		}
	}
}

// TestFullReportLater has n3 fall behind by ten entries a second for as long as anybody looks.
func TestFullReportLater(t *testing.T) {
	from := time.Now()
	r := fullRulesRun(t)
	var looks []fullLogLook
	for i := range 100 {
		looks = append(looks, fullLogLook{fullSeconds(from, float64(i)), 1000, map[string]uint64{"n2": 0, "n3": uint64(10 * i)}})
	}
	r.reportLater(fullAlonePart{"rules", from, fullSeconds(from, 20)}, looks)
	got := map[string]float64{}
	for _, check := range r.checks {
		got[check.What] = check.Got
	}
	if want := map[string]float64{"rules: entries that n2 lacks 1m0s after its end": 0, "rules: entries that n3 lacks 1m0s after its end": 800}; !maps.Equal(got, want) {
		t.Errorf("the report is %v, want %v", got, want)
	}
	if len(r.missing) != 0 {
		t.Errorf("without a result are %q", r.missing)
	}
	if r.reportLater(fullAlonePart{"unseen", from, fullSeconds(from, 60)}, looks); len(r.missing) != 1 {
		t.Errorf("a part after which nobody looked gives %q", r.missing)
	}
}

// TestFullHeldByEach has three servers say what they hold of a stream, beside another one that all hold alike.
func TestFullHeldByEach(t *testing.T) {
	for _, row := range []struct {
		name   string
		held   [3]uint64
		differ int
	}{
		{"all hold the same", [3]uint64{9, 9, 9}, 0},
		{"n2 is behind", [3]uint64{9, 7, 9}, 1},
		{"n3 is behind", [3]uint64{9, 9, 7}, 1},
		{"n1 is behind", [3]uint64{7, 9, 9}, 2},
	} {
		r := fullRulesRun(t)
		r.cluster = &plainCluster{}
		for _, messages := range row.held {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"account_details": [{"stream_detail": [{"name": "OTHER", "state": {"messages": 5}}, {"name": %q, "state": {"messages": %d, "first_seq": 1, "last_seq": %d}}]}]}`, plainMessages, messages, messages)
			}))
			t.Cleanup(server.Close)
			_, port, _ := strings.Cut(server.Listener.Addr().String(), ":")
			r.cluster.monitor = append(r.cluster.monitor, must(strconv.Atoi(port)))
		}
		held, _, differ, err := r.heldByEach(plainMessages)
		got := [3]uint64{held[0].Messages, held[1].Messages, held[2].Messages}
		if err != nil || differ != row.differ || got != row.held {
			t.Errorf("%s: the servers hold %v and %d differ, %v, want %v and %d", row.name, got, differ, err, row.held, row.differ)
		}
		if _, _, differ, err := r.heldByEach("GONE"); err == nil || differ != 3 {
			t.Errorf("%s: of a stream that no server names %d differ, %v", row.name, differ, err)
		}
	}
}
