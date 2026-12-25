package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type roundTripGroup string

const (
	roundTripAskGroup              roundTripGroup = "ask reads"
	roundTripThreadGroup           roundTripGroup = "reply thread and comment reads"
	roundTripInboxGroup            roundTripGroup = "Inbox reads"
	roundTripAssignedInboxGroup    roundTripGroup = "assigned Inbox reads"
	roundTripProjectInboxGroup     roundTripGroup = "project Inbox reads"
	roundTripDisplayTreeGroup      roundTripGroup = "display-tree reads"
	roundTripInboxDisplayTreeGroup roundTripGroup = "Inbox display-tree reads"
	roundTripLimitedMemberGroup    roundTripGroup = "a limited member's ask reads"
)

type roundTripExtra string

const (
	roundTripRowRead         roundTripExtra = ""
	roundTripReplyBlockKinds roundTripExtra = "reply-block-kinds"
	roundTripDisplayTrees    roundTripExtra = "display-trees"
	roundTripMissingRoots    roundTripExtra = "missing-roots"
	roundTripStoredRoster    roundTripExtra = "stored-roster"
	roundTripLimitedMember   roundTripExtra = "limited-member"
)

type roundTripRead struct {
	extra roundTripExtra
	row   roundTripRoute
}

func roundTripReads(atCut bool) []roundTripRead {
	var reads []roundTripRead
	for _, row := range roundTripRoutes {
		reads = append(reads, roundTripRead{row: row})
	}
	reads = append(reads, roundTripRead{extra: roundTripReplyBlockKinds})
	for _, row := range roundTripRoutes {
		reads = append(reads, roundTripRead{extra: roundTripDisplayTrees, row: row})
	}
	if !atCut {
		reads = append(reads, roundTripRead{extra: roundTripMissingRoots}, roundTripRead{extra: roundTripStoredRoster})
	} else {
		reads = append(reads, roundTripRead{extra: roundTripLimitedMember})
	}
	return reads
}

func roundTripGroupOf(read roundTripRead, atCut bool) roundTripGroup {
	inbox := read.row.pattern == inboxRoute
	switch {
	case read.extra == roundTripReplyBlockKinds && atCut:
		return roundTripDisplayTreeGroup
	case read.extra == roundTripReplyBlockKinds:
		return roundTripAskGroup
	case read.extra == roundTripDisplayTrees && inbox:
		return roundTripInboxDisplayTreeGroup
	case read.extra == roundTripDisplayTrees:
		return roundTripDisplayTreeGroup
	case read.extra == roundTripMissingRoots, read.extra == roundTripStoredRoster:
		return roundTripThreadGroup
	case read.extra == roundTripLimitedMember:
		return roundTripLimitedMemberGroup
	case inbox && atCut && read.row.query == "assignee=me":
		return roundTripAssignedInboxGroup
	case inbox && atCut && strings.HasPrefix(read.row.query, "project="):
		return roundTripProjectInboxGroup
	case inbox:
		return roundTripInboxGroup
	}
	switch read.row.pattern {
	case singleAskRoute, v2AskRoute, issueAsksRoute, v2IssueAsksRoute, artifactAsksRoute, v2ArtifactAsksRoute:
		return roundTripAskGroup
	default:
		return roundTripThreadGroup
	}
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripAskGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripDisplayTreeGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripInboxDisplayTreeGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripThreadGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripInboxGroup)
}

// TestTheRoundTripCorpusHoldsEachKindAtItsSizeAtACut is the first case of
// api_round_trips_at_a_cut_test, so the corpus fill it pays lands in no case that counts reads.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheRoundTripCorpusHoldsEachKindAtItsSizeAtACut(t *testing.T) {
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, corpus := openRoundTripCorpus(t, n)
			cut := databaseCut(t, database)
			handler, _, _ := newTestServer(t, testServerOptions{store: database, settle: time.Hour})
			requireRoundTripCorpusHolds(t, handler, corpus, n, func(path string) string { return withAsOf(t, path, cut) })
		})
	}
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAskGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheLimitedMembersAskReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripLimitedMemberGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripThreadGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAssignedInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAssignedInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheProjectInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripProjectInboxGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripDisplayTreeGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInboxDisplayTreeGroup)
}

var roundTripCorpora = map[int]threadCorpus{}

func openRoundTripCorpus(t *testing.T, n int) (*store.Store, threadCorpus) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: fmt.Sprintf("the round-trip thread corpus of %d items of each kind (seedThreadCorpus)", n),
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, served, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
			defer stop()
			served.suggestionTimeout = spentRelatedAllowance
			roundTripCorpora[n] = seedThreadCorpus(t, handler, served, database, n)
			return nil
		},
	})
	corpus, seeded := roundTripCorpora[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template and no corpus", n)
	}
	return database, corpus
}

func testRoundTripReads(t *testing.T, atCut bool, group roundTripGroup) {
	t.Helper()
	var reads []roundTripRead
	for _, read := range roundTripReads(atCut) {
		if roundTripGroupOf(read, atCut) == group {
			reads = append(reads, read)
		}
	}
	if len(reads) == 0 {
		t.Fatalf("no round-trip read is in the group of %s (atCut %t)", group, atCut)
	}
	table := roundTripTable(t, atCut)
	when := "present"
	if atCut {
		when = "cut"
	}
	counts := map[string]readCounts{}
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, corpus := openRoundTripCorpus(t, n)
			var cut asof.Cut
			if atCut {
				cut = databaseCut(t, database)
			}
			names, descriptions := roundTripStatementNames(t, cut)
			rig := newReadWireRig(t, database, 2, testServerOptions{})
			// Start both connections before taking any readings; each has its own pgx cache.
			first, second := rig.acquire(t), rig.acquire(t)
			first.Release()
			second.Release()
			targetAt := func(t *testing.T, target string) string {
				if atCut {
					return withAsOf(t, target, cut)
				}
				return target
			}
			for i, read := range reads {
				switch read.extra {
				case roundTripRowRead:
					t.Run(read.row.label(), func(t *testing.T) {
						runRoundTripRow(t, rig, table, read.row, targetAt(t, read.row.target(corpus)), n, when, names, descriptions, counts)
					})
				case roundTripDisplayTrees:
					if i > 0 && reads[i-1].extra == roundTripDisplayTrees {
						continue
					}
					t.Run(string(read.extra), func(t *testing.T) {
						for _, tree := range reads[i:] {
							if tree.extra != roundTripDisplayTrees {
								break
							}
							t.Run(tree.row.label(), func(t *testing.T) {
								runDisplayTreeRow(t, rig, table, tree.row, targetAt(t, tree.row.target(corpus)), n, when, names, descriptions, counts)
							})
						}
					})
				case roundTripReplyBlockKinds:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripReplyBlockKinds(t, rig, corpus, targetAt, n, when, table, names, descriptions, counts)
					})
				case roundTripMissingRoots:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripMissingRoots(t, rig, n, when, table, names, descriptions)
					})
				case roundTripStoredRoster:
					t.Run(string(read.extra), func(t *testing.T) {
						seed, _, _ := newTestServer(t, testServerOptions{store: rig.database, settle: time.Hour})
						testRoundTripRoster(t, rig.database, seed, rig.handler, n, table, names, descriptions, counts)
					})
				case roundTripLimitedMember:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripLimitedMember(t, rig, corpus, n, table, counts)
					})
				default:
					t.Fatalf("no reader for the round-trip read %q", read.extra)
				}
			}
		})
	}
}

func testRoundTripLimitedMember(t *testing.T, rig readWireRig, corpus threadCorpus, n int, table *strings.Builder, counts map[string]readCounts) {
	t.Helper()
	seedMember(t, rig.database, Deps{}, accessRestricted, "restricted", "")
	for _, project := range []string{"RHEAVY", "RINB"} {
		granted := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+accessRestricted, nil, "alice")
		if granted.Code != http.StatusOK {
			t.Fatalf("grant %s to the limited member: %d %s", project, granted.Code, granted.Body.String())
		}
	}
	cut := databaseCut(t, rig.database)
	names, descriptions := roundTripStatementNames(t, cut)
	limited := rig
	limited.login = accessRestricted
	for _, row := range roundTripRoutes {
		if row.query != "" || row.pattern != singleAskRoute && row.pattern != issueAsksRoute {
			continue
		}
		stages, status, code := row.expected("cut")
		for i, stage := range stages {
			if at := slices.Index(stage, "asof.AskAnchorBlocksNotGivenStatement"); at >= 0 {
				stages[i] = slices.Insert(slices.Clone(stage), at+1, "pastWaitingOnStatement")
			}
		}
		owner := "seenAskStatement"
		if row.pattern == issueAsksRoute {
			owner = "sightIssueStatement"
		}
		t.Run(row.label(), func(t *testing.T) {
			runRoundTripRead(t, limited, table, row, row.label()+" (a limited member)", slices.Concat(sightGateStages, []readStage{{owner}}),
				stages, status, code, withAsOf(t, row.target(corpus), cut), n, "cut", names, descriptions, counts)
		})
	}
}
