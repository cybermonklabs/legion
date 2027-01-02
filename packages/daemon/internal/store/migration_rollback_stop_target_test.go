package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

// stopTargetStops are the live stops E6's way back words, each made live on stopPayloadStore's stop:
// the stopped issue open in Dispatch, or the claim the stop released, queued with its last start
// before the stop. refused is the start of the refusal that names it.
var stopTargetStops = []struct{ name, seed, refused string }{
	{"a stopped issue open in Dispatch", `update issues set dispatch_status = 'in_progress' where key = 'LEGION-903'`,
		"a stop holds LEGION-903,"},
	{"a stopped claim that can relaunch from its last start before the stop", `update claims set last_start_row = 900 where issue = 'LEGION-903'`,
		"a stop released legion-LEGION-903-architect of LEGION-903,"},
}

// stopTargetStore is stopPayloadStore with seed run on it, "" for none.
func stopTargetStore(t *testing.T, seed string) *Store {
	t.Helper()
	st, _ := stopPayloadStore(t)
	if seed != "" {
		execAll(t, st, seed)
	}
	return st
}

// stopTargetGroup is the ways back of versions, in the order given, in the one grouped transaction
// the stop ways back's headers ask for.
func stopTargetGroup(t *testing.T, versions ...int) string {
	t.Helper()
	blocks := make([]string, 0, len(versions))
	for _, version := range versions {
		blocks = append(blocks, wayBackOf(t, version, fmt.Sprintf("stop migration %d", version)))
	}
	return stopTargetGrouped(blocks)
}

// stopTargetChain is every way back above below, newest first, grouped as stopTargetGroup groups.
func stopTargetChain(t *testing.T, below int) string {
	t.Helper()
	chain, err := migrations.WaysBackAbove(below)
	if err != nil || len(chain) == 0 {
		t.Fatalf("the ways back above %d = %d, %v; want at least one", below, len(chain), err)
	}
	blocks := make([]string, 0, len(chain))
	for _, wayBack := range chain {
		blocks = append(blocks, strings.ReplaceAll(wayBack.Block, "<PROJECT>", "LEGION"))
	}
	return stopTargetGrouped(blocks)
}

// stopTargetGrouped takes each block's own begin; and commit; lines off and wraps the blocks in one
// transaction, as the guide's grouped run does.
func stopTargetGrouped(blocks []string) string {
	group := []string{"begin;"}
	for _, block := range blocks {
		for line := range strings.SplitSeq(block, "\n") {
			if line != "begin;" && line != "commit;" {
				group = append(group, line)
			}
		}
	}
	return strings.Join(append(group, "commit;"), "\n")
}

// checkStopTarget runs block on st as an operator runs it. With refused "" it holds that the block
// ran, leaving the stop migrations' version rows as versions and the stop columns with their values;
// otherwise that it refused, naming refused, with SQLSTATE code unless code is "", and changed nothing.
func checkStopTarget(t *testing.T, st *Store, block, refused, code string, versions []string) {
	t.Helper()
	before, columns := stopPayloadShape(t, st), stopColumns(t, st)
	_, err := openWayBackConn(t, st).run(t, block, "")
	if refused == "" {
		if err != nil {
			t.Fatalf("the ways back beside this stop = %v; want them run, since their target keeps it", err)
		}
		if got := stopVersions(t, st); !slices.Equal(got, versions) {
			t.Fatalf("after the ways back the store records %q; want %q", got, versions)
		}
		if got := stopColumns(t, st); !slices.Equal(got, columns) {
			t.Fatalf("after the ways back the stop columns read %q; want %q kept", got, columns)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), refused) || (code != "" && stopPayloadSQLState(err) != code) {
		t.Fatalf("the ways back = %v (SQLSTATE %q); want a refusal naming %q, SQLSTATE %q", err, stopPayloadSQLState(err), refused, code)
	}
	if after := stopPayloadShape(t, st); !slices.Equal(after, before) {
		t.Fatalf("the refused ways back changed the store to %q; want %q as it was", after, before)
	}
}

// TestTheStopWaysBackRefuseALiveStopOnlyBelowAReleaseThatKeepsIt: a rollback from this release to
// E6's release (#13713), or to this release before its migrations above IssueStoppedByVersion, lands
// on a release that reads stopped_by and the claim fence stopped_start_row, so it runs beside a live
// stop. A rollback below both stop migrations, newest way back first in one transaction, lands on a
// release that reads neither, so it refuses each live stop and changes nothing. Each pair carries its
// control: a supported pair refuses what its target cannot read (to E6's release, a row with
// foldedClose; to this release, the same stop once the rollback goes below both), and the refused pair
// runs once the stop's refusal has ended.
func TestTheStopWaysBackRefuseALiveStopOnlyBelowAReleaseThatKeepsIt(t *testing.T) {
	t.Parallel()
	e6 := []string{fmt.Sprintf("version %d", IssueStoppedByVersion)}
	both := []string{fmt.Sprintf("version %d", stopSourceVersion), fmt.Sprintf("version %d", IssueStoppedByVersion)}
	for _, stop := range stopTargetStops {
		for _, tc := range []struct {
			name, seed, block, refused, code string
			row                              bool
			versions                         []string
		}{
			{"to E6's release", stop.seed, stopTargetGroup(t, stopSourceVersion), "", "", false, e6},
			{"control: to E6's release beside a row with foldedClose", stop.seed, stopTargetGroup(t, stopSourceVersion),
				fmt.Sprintf("row %d, supervise of %s, with foldedClose", stopPayloadQueuedRow, stopPayloadIssue), stopPayloadRefusal, true, nil},
			{"to this release before its newest migrations", stop.seed, stopTargetChain(t, IssueStoppedByVersion), "", "", false, both},
			{"control: below both, every way back from this release", stop.seed, stopTargetChain(t, stopSourceVersion-1), stop.refused, "", false, nil},
			{"below both, newest first", stop.seed, stopTargetGroup(t, IssueStoppedByVersion, stopSourceVersion), stop.refused, "", false, nil},
			{"control: below both, newest first, the stop's refusal ended", "", stopTargetGroup(t, IssueStoppedByVersion, stopSourceVersion), "", "", false, nil},
		} {
			t.Run(stop.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				st := stopTargetStore(t, tc.seed)
				if tc.row {
					kind, payload := stopPayloadRow(t, "foldedClose")
					if _, err := st.Pool().Exec(t.Context(), stopPayloadQueue, stopPayloadQueuedRow, kind, stopPayloadIssue, payload); err != nil {
						t.Fatalf("queue the row with foldedClose: %v", err)
					}
				}
				checkStopTarget(t, st, tc.block, tc.refused, tc.code, tc.versions)
			})
		}
	}
}

// TestTheStopMarksWayBackRefusesALiveStopTheAllTreesReleaseCannotKeep: E6's way back goes back to the
// all-tree's release that holds stopSourceVersion only, which reads stopped_by on its task path alone
// and no claim fence, or, once the all-tree's way back has run to E6's release beside the same live
// stop, below both. Neither keeps a stop, so in either order it refuses each live stop and changes
// nothing; the control runs it in the same order once the stop's refusal has ended.
func TestTheStopMarksWayBackRefusesALiveStopTheAllTreesReleaseCannotKeep(t *testing.T) {
	t.Parallel()
	for _, stop := range stopTargetStops {
		for _, first := range []int{0, stopSourceVersion} {
			order, kept := "to the all-tree's release", []string{fmt.Sprintf("version %d", stopSourceVersion)}
			if first != 0 {
				order, kept = "below both, the all-tree's way back first", nil
			}
			for _, live := range []bool{true, false} {
				name, seed, refused := stop.name+"/"+order, stop.seed, stop.refused
				if !live {
					name, seed, refused = stop.name+"/control: "+order+", the stop's refusal ended", "", ""
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					st := stopTargetStore(t, seed)
					if first != 0 {
						checkStopTarget(t, st, stopTargetGroup(t, first), "", "", []string{fmt.Sprintf("version %d", IssueStoppedByVersion)})
					}
					checkStopTarget(t, st, stopTargetGroup(t, IssueStoppedByVersion), refused, "", kept)
				})
			}
		}
	}
}
