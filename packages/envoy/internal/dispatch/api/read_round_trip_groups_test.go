package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	roundTripNoReplies       roundTripExtra = "no-replies"
	roundTripDeletedPosts    roundTripExtra = "deleted-posts"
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
		reads = append(reads, roundTripRead{extra: roundTripMissingRoots}, roundTripRead{extra: roundTripStoredRoster}, roundTripRead{extra: roundTripDeletedPosts})
	} else {
		reads = append(reads, roundTripRead{extra: roundTripLimitedMember})
	}
	return append(reads, roundTripRead{extra: roundTripNoReplies})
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
	case read.extra == roundTripDisplayTrees, read.extra == roundTripDeletedPosts:
		return roundTripDisplayTreeGroup
	case read.extra == roundTripMissingRoots, read.extra == roundTripStoredRoster, read.extra == roundTripNoReplies:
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

// TestTheFirstPartOfTheRoundTripCorpusHoldsItsRepliesAndWordingsAtACut is the first of the four
// cases that open api_round_trips_at_a_cut_test and make the corpus templates its cases that count
// reads clone, so no fill lands in one of those. The 1,000-item corpus is a chain of templates, one
// per part of its fill (roundTripCorpusParts); each of the first three cases opens the next one, so
// it pays one part and checks at a cut the kinds that part adds. Each part ends in an analyze, so
// no case plans its reads from statistics that autovacuum took halfway through the copies.
// openRoundTripCorpusPart makes the parts before the one it opens where no case has, so a run of
// one case alone, or in any order, fills the same corpus.
//
// This case opens the part that writes the handler's items, the copies of ask replies, backlinks
// and comment replies, and the long ask's wordings. A read at a cut omits the backlink count, which
// the fill reads at the present.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheFirstPartOfTheRoundTripCorpusHoldsItsRepliesAndWordingsAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, 1)
	read := roundTripSeedRead[askRead](t, handler, at("/api/v1/asks/"+corpus.ask))
	requireSeedCount(t, "long-ask replies", len(read.Replies), 1000)
	requireSeedCount(t, "long-ask edits", len(read.Edits), 1000)
	comments := roundTripSeedRead[commentRead](t, handler, at("/api/v1/comments/"+corpus.comment))
	requireSeedCount(t, "comment thread replies", len(comments.Replies), 1000)
}

// TestTheSecondPartOfTheRoundTripCorpusHoldsItsAsksAtACut opens the part that writes the copies of
// issue asks and document asks.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheSecondPartOfTheRoundTripCorpusHoldsItsAsksAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, 2)
	requireRoundTripListedAsksHold(t, handler, corpus, 1000, at)
	requireRoundTripInboxHolds(t, handler, 1000, at)
}

// TestTheThirdPartOfTheRoundTripCorpusHoldsItsAnswersAtACut opens the part that writes the
// personal threads, whose pages serve no cut, and the long ask's answers.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheThirdPartOfTheRoundTripCorpusHoldsItsAnswersAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, len(roundTripCorpusParts))
	read := roundTripSeedRead[askRead](t, handler, at("/api/v1/asks/"+corpus.ask))
	requireSeedCount(t, "long-ask answers", len(read.Answers), 1000)
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheOneItemRoundTripCorpusHoldsEachKindAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1, len(roundTripCorpusParts))
	requireRoundTripCorpusHolds(t, handler, corpus, 1, at)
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
	database := openRoundTripCorpusPart(t, n, len(roundTripCorpusParts))
	corpus, seeded := roundTripCorpora[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template and no corpus", n)
	}
	return database, corpus
}

func openRoundTripCorpusPart(t *testing.T, n, part int) *store.Store {
	t.Helper()
	var filled *storetest.Filled
	for at, fill := range roundTripCorpusParts[:part] {
		filled = &storetest.Filled{
			Key:  fmt.Sprintf("the round-trip thread corpus of %d items of each kind through part %d (roundTripCorpusParts)", n, at+1),
			From: filled,
			Fill: func(_ context.Context, database *store.Store) error {
				handler, _, served, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
				defer stop()
				defer testwait.Receive(t, "the server's boot mark", served.bootMark)
				served.suggestionTimeout = spentRelatedAllowance
				fill(t, handler, served, database, n)
				return nil
			},
		}
	}
	return storetest.OpenFilled(t, *filled)
}

func openRoundTripCorpusPartAtACut(t *testing.T, n, part int) (http.Handler, threadCorpus, func(path string) string) {
	t.Helper()
	database := openRoundTripCorpusPart(t, n, part)
	cut := databaseCut(t, database)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, settle: time.Hour})
	return handler, roundTripSeedOf(t, n).c, func(path string) string { return withAsOf(t, path, cut) }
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
				case roundTripNoReplies:
					t.Run(string(read.extra), func(t *testing.T) {
						seed, _, _ := newTestServer(t, testServerOptions{store: rig.database, settle: time.Hour})
						testRoundTripAsksWithoutReplies(t, rig, seed, n, when, table, counts)
					})
				case roundTripDeletedPosts:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripDeletedPosts(t, rig, corpus, n, table, names, descriptions, counts)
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

func testRoundTripAsksWithoutReplies(t *testing.T, rig readWireRig, seed http.Handler, n int, when string, table *strings.Builder, counts map[string]readCounts) {
	t.Helper()
	question := func(i int) []string { return []string{fmt.Sprintf("Question %04d without a reply?", i)} }
	issue := createInteractionIssue(t, seed, "RBARE", "Asks without replies", "Scale fixture.").Key
	ask := createAnswerListAsk(t, seed, issue, question(0)[0])
	copyRoundTripUnit(t, rig.database, roundTripUnit{ids: []string{ask.ID}, tokens: question(0)}, 1, n, question)
	cut := databaseCut(t, rig.database)
	names, descriptions := roundTripStatementNames(t, cut)
	for _, form := range []struct{ pattern, query, target string }{
		{issueAsksRoute, "thread=1", "/api/v1/issues/" + issue + "/asks?thread=1"},
		{inboxRoute, "project=RDOC", "/api/v1/inbox?project=RBARE"},
		{v2AsksRoute, "project=RINB&state=open&include=thread", "/api/v2/asks?project=RBARE&state=open&include=thread"},
	} {
		listed := dispatchRequest(t, seed, http.MethodGet, form.target, nil, rig.login).Body.String()
		if held := strings.Count(listed, "without a reply?"); held < n && form.pattern != v2AsksRoute {
			t.Fatalf("%s holds %d of the %d asks: %.300s", form.target, held, n, listed)
		}
		row, target := roundTripRowOf(t, form.pattern, form.query), form.target
		if when == "cut" {
			target = withAsOf(t, target, cut)
		}
		stages, status, code := row.expected(when)
		t.Run(form.target, func(t *testing.T) {
			runRoundTripRead(t, rig, table, row, "GET "+form.target+" (no ask has a reply)", sightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
		})
	}
}

func testRoundTripDeletedPosts(t *testing.T, rig readWireRig, corpus threadCorpus, n int, table *strings.Builder,
	names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	deleted, err := rig.database.Pool.Exec(t.Context(), `
		update comments
		set body = '', suggestion = null, replies_to_block = null, deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb
		where $1 in (id, reply_to)
	`, corpus.comment)
	if err != nil {
		t.Fatal(err)
	}
	requireSeedCount(t, "deleted posts of the comment thread", int(deleted.RowsAffected()), n+1)
	for _, row := range []roundTripRoute{roundTripRowOf(t, v1CommentRoute, ""), roundTripRowOf(t, v2CommentRoute, "")} {
		t.Run(row.label(), func(t *testing.T) {
			pmdoc.ForgetDisplayTreesForTest()
			stages, status, code := row.expected("present")
			response, read := rig.request(t, row.target(corpus), true)
			measurement := measureRead(t, names, descriptions, read)
			label := row.label() + " (Dispatch-Trees: 1, every post deleted)"
			reportReadResponse(t, table, label, n, "present", "cold", response, measurement, status, code)
			row.requireStages(t, measurement, "present", status, stages)
			compareRoundTripSizes(t, counts, label, n, measurement)
		})
	}
}
