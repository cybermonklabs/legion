//go:build catchupload

package loadrun

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestFullNames has the leader, n1, name a session's last copy at two looks beside what the three servers hold.
func TestFullNames(t *testing.T) {
	type look struct {
		named uint64
		held  [3]uint64
	}
	whole := [3]uint64{5, 5, 5}
	for _, row := range []struct {
		name          string
		first, second look
		// later is a copy that every server stores after the leader has said that its last one is 5.
		later             uint64
		wrong, lost, sole float64
		// still is how many of the wrong ones show at the second look too.
		still float64
		looks int
	}{
		{name: "all is well", first: look{5, whole}, looks: 1},
		{name: "a session without a copy", looks: 1},
		{name: "the leader names an older one", first: look{3, whole}, second: look{3, whole}, wrong: 1, still: 1, looks: 2},
		{name: "the leader names none", first: look{0, whole}, second: look{0, whole}, wrong: 1, still: 1, looks: 2},
		{name: "the leader lost it", first: look{3, [3]uint64{3, 5, 5}}, second: look{3, [3]uint64{3, 5, 5}}, lost: 1, looks: 2},
		{name: "another server lost it", first: look{5, [3]uint64{5, 5, 0}}, second: look{5, [3]uint64{5, 5, 0}}, lost: 1, looks: 2},
		{name: "another server alone holds it", first: look{0, [3]uint64{0, 0, 5}}, second: look{0, [3]uint64{0, 0, 5}}, sole: 1, looks: 2},
		{name: "the leader alone holds it", first: look{5, [3]uint64{5, 0, 0}}, second: look{5, [3]uint64{5, 0, 0}}, sole: 1, looks: 2},
		{name: "the leader names one that no file holds yet", first: look{6, whole}, looks: 1},
		{name: "a moment later the leader names it", first: look{3, whole}, second: look{5, whole}, wrong: 1, looks: 2},
		{name: "a moment later the server holds it", first: look{5, [3]uint64{5, 3, 5}}, second: look{5, whole}, looks: 2},
		{name: "all three differ", first: look{3, [3]uint64{3, 4, 5}}, second: look{3, [3]uint64{3, 4, 5}}, lost: 1, looks: 2},
		{name: "a copy comes while the leader is asked", first: look{5, whole}, later: 6, looks: 1},
	} {
		for _, planted := range []bool{false, true} {
			// blind is the planted miss that does not show.
			for _, blind := range []string{"", fullPlantNone, fullPlantOlder} {
				if blind != "" && !planted {
					continue
				}
				synctest.Test(t, func(t *testing.T) {
					r := fullRulesRun(t)
					r.ctx = t.Context()
					const session, none, older = 1, 2, 3
					began, asks := time.Now(), 0
					now := func() look {
						if time.Since(began) < fullLookAgain {
							return row.first
						}
						return row.second
					}
					asked := []fullNames{{session: session, subject: "asked"}}
					if planted {
						asked = append(asked, fullNames{session: none, planted: fullPlantNone}, fullNames{session: older, planted: fullPlantOlder})
					}
					r.judgeNames("rules", asked, func() (string, uint64) { return "n1", 5 }, func(n fullNames) (uint64, error) {
						switch n.planted {
						case "":
							asks++
							return now().named, nil
						case blind:
							return 9, nil
						case fullPlantOlder:
							return 8, nil
						}
						return 0, nil
					}, func(server int, last uint64) ([]uint64, error) {
						newest := make([]uint64, r.c.sessions())
						newest[session], newest[none], newest[older] = now().held[server], 9, 9
						if row.later != 0 && last >= row.later {
							newest[session] = row.later
						}
						return newest, nil
					})
					if asks != row.looks {
						t.Errorf("%s: the leader is asked %d times, want %d", row.name, asks, row.looks)
					}
					want := map[string]float64{"holds and does not name": row.wrong, "at the second look too": row.still, "has lost": row.lost, "alone holds": row.sole}
					misses := int(row.wrong + row.lost)
					if planted {
						want["is made to miss"] = 2
						if blind != "" {
							want["is made to miss"] = 1
							misses++
						}
					}
					for words, got := range want {
						found := slices.IndexFunc(r.checks, func(check plainCheck) bool { return strings.Contains(check.What, words) })
						if found < 0 || r.checks[found].Got != got {
							t.Errorf("%s, planted %t, blind to %q: the judge says %+v, want %g for %q", row.name, planted, blind, r.checks, got, words)
						}
					}
					if failed := r.failed("7"); len(failed) != misses || len(r.missing) != 0 {
						t.Errorf("%s, planted %t, blind to %q: %d misses, want %d: %+v; without a result are %q", row.name, planted, blind, len(failed), misses, failed, r.missing)
					}
				})
			}
		}
	}
	for _, asking := range []bool{true, false} {
		r := fullRulesRun(t)
		r.ctx = t.Context()
		broken := errors.New("no answer")
		r.judgeNames("rules", []fullNames{{session: 1}}, func() (string, uint64) { return "n1", 5 }, func(fullNames) (uint64, error) {
			if asking {
				return 0, broken
			}
			return 0, nil
		}, func(int, uint64) ([]uint64, error) {
			if asking {
				newest := make([]uint64, r.c.sessions())
				newest[1] = 5
				return newest, nil
			}
			return nil, broken
		})
		if len(r.missing) != 1 || len(r.checks) != 0 {
			t.Errorf("where a server does not answer, the leader %t, without a result are %q, and the checks are %+v", asking, r.missing, r.checks)
		}
	}
}

// TestFullNamesLead has the lead move to n2 before and after each of two looks, for good and for that moment alone.
// Another server's answers are no answers of n1, and what n1 missed at the first look stays a miss.
func TestFullNamesLead(t *testing.T) {
	for _, row := range []struct {
		question int
		misses   int
	}{{1, 0}, {2, 0}, {3, 1}, {4, 1}} {
		for _, stays := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				r := fullRulesRun(t)
				r.ctx = t.Context()
				questions := 0
				r.judgeNames("rules", []fullNames{{session: 1}}, func() (string, uint64) {
					if questions++; questions == row.question || stays && questions > row.question {
						return "n2", 5
					}
					return "n1", 5
				}, func(fullNames) (uint64, error) { return 3, nil }, func(int, uint64) ([]uint64, error) {
					newest := make([]uint64, r.c.sessions())
					newest[1] = 5
					return newest, nil
				})
				if failed := r.failed("7"); len(r.missing) != 1 || len(failed) != row.misses || len(r.checks) != row.misses {
					t.Errorf("n2 leads at question %d, and stays %t: without a result are %q, and the checks are %+v, want %d misses", row.question, stays, r.missing, r.checks, row.misses)
				}
			})
		}
	}
}

// TestFullNewestIn reads the newest copies of two sessions from a server's files, in which one that the mailbox dropped and
// one that the server deleted still lie, and one more has come since.
func TestFullNewestIn(t *testing.T) {
	r := fullRulesRun(t)
	r.firsts = map[string]uint64{}
	r.cluster = &plainCluster{roots: []string{t.TempDir()}}
	copied := func(number uint64, session int) []byte {
		return fullMessageBytes(number, fullSubject(r.c.name(session), "aa"), "NATS/1.0\r\n"+fullFromHeader+": log/12\r\n"+fullBeforeHeader+": 1\r\n\r\n", "hello")
	}
	dir := r.blocksDir(0, plainMail)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	block := slices.Concat(copied(2, 3), copied(3, 1), copied(4, 2), copied(5, 1), fullMessageBytes(6|1<<63, "", "", ""), copied(7, 2))
	if err := os.WriteFile(filepath.Join(dir, "1.blk"), block, 0o644); err != nil {
		t.Fatal(err)
	}
	newest, err := r.newestIn(0, 3, 6)
	if err != nil || newest[1] != 5 || newest[2] != 4 || newest[3] != 0 {
		t.Errorf("the newest copies are %v, %v, want 5, 4 and none", newest[:4], err)
	}
}
