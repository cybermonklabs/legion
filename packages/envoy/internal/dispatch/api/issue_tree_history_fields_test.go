package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var historicalTreeFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "historical-tree")

type historicalTreeMember struct {
	class  string
	shape  string
	list   bool
	reason string
}

type historicalTreeShape struct {
	members map[string]historicalTreeMember
	arms    []string
}

type historicalTreeExample struct {
	name   string
	answer displaymodel.HistoricalIssueTreeRead
	absent []string
}

func historyTime(t *testing.T, text string) *time.Time {
	t.Helper()
	return new(parseTimestamp(t, text))
}

const (
	historyA2   = docstest.HistoryA2
	historyA3   = "80720000-0000-4000-8000-000000000003"
	historyA4   = "80720000-0000-4000-8000-000000000004"
	historyA5   = "80720000-0000-4000-8000-000000000005"
	historyA8   = "80720000-0000-4000-8000-000000000008"
	historyA10  = docstest.HistoryA10
	historyS2   = "80720000-0000-4000-8000-000000000021"
	historyS9   = "80720000-0000-4000-8000-000000000023"
	historyQ    = "80720000-0000-4000-8000-000000000101"
	historyZ    = "80720000-0000-4000-8000-000000000201"
	historyA4MD = ":::decision{#d-one uncertainty=\"high\" uncertainty_reason=\"Need evidence.\"}\nKeep café.\n:::\n"
	historyA3MD = ":::check{#c-one serves=\"dispatch://HIST-1/spec#b-r-one@v1\" surface=\"api\" run=\"printf ok\" when=\"before_merge\" negative_control=\"print bad\"}\nPass café.\n:::\n"
	historyA8MD = ":::requirement{#r-eight}\nEight <span data-proof=\"comment\" data-id=\"m-eight\" data-by=\"user:alice\">saved</span>.\n:::\n"
	historyKSum = "ba98c6558ae461c37395c5cf6760982f82b75c69dd628645e0291790b574a4c5"
)

func historicalComplete(content string) displaymodel.HistoricalTreeHistory {
	return displaymodel.HistoricalTreeHistory{
		Content: content, Boundary: contracts.HistoricalTreeBoundaryRecordingEvent,
		Membership: contracts.HistoricalTreeMembershipComplete, Incomplete: []displaymodel.HistoricalTreeIncomplete{},
	}
}

var historicalUnplaced = []string{"parent", "rank", "placement_seq", "author", "state", "visibility", "made_at", "attributes"}

func historicalBlockNodes(t *testing.T, version docs.LegacyVersion, slug string, first int) ([]displaymodel.HistoricalTreeNode, []string) {
	t.Helper()
	view, err := docs.BuildLegacySourceView(version)
	if err != nil {
		t.Fatalf("build the source view of version %d of %s: %v", version.Number, version.ArtifactID, err)
	}
	var nodes []displaymodel.HistoricalTreeNode
	var absent []string
	for position, block := range view.Blocks {
		if block.Typed == nil {
			continue
		}
		prefix := "/nodes/" + strconv.Itoa(first+len(nodes)) + "/"
		for _, member := range historicalUnplaced {
			absent = append(absent, prefix+member)
		}
		absent = append(absent, prefix+"no_conversation")
		if block.Type == "requirement" {
			absent = append(absent, prefix+"checks")
		}
		nodes = append(nodes, displaymodel.HistoricalTreeNode{
			Kind: "block", ID: block.ID, BlockID: block.BlockID, Supertag: block.Type, Role: "query",
			Text:     view.Markdown[block.Typed.From:block.Typed.To],
			Document: &displaymodel.HistoricalTreeDocument{ArtifactID: view.ArtifactID, Slug: slug, Position: position},
		})
	}
	return nodes, absent
}

func historicalTreeExamples(t *testing.T) []historicalTreeExample {
	t.Helper()
	a1 := uuid.MustParse(docstest.HistoryA1)
	alice := model.Actor{Kind: "user", ID: "alice"}

	spec := displaymodel.HistoricalIssueTreeRead{
		Issue: "HIST-1", View: "spec", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMarkdown),
		Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(docstest.HistoryA1)}, Tuples: []displaymodel.HistoricalTreeTuple{},
	}
	nodes, specAbsent := historicalBlockNodes(t, docs.LegacyVersion{ArtifactID: a1, Number: 1, RefKey: docstest.HistoryA1RefKey, Markdown: docstest.HistoryA1Markdown}, "spec", 0)
	spec.Nodes = append(nodes, displaymodel.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000304", Supertag: "comment", Role: "context",
		Parent: &displaymodel.HistoricalTreeParent{Kind: "block", ID: "HIST-1/spec#r-one", Supertag: "requirement", FirstLine: "Café 🧪 echo echo."},
		Author: []model.Actor{alice}, MadeAt: historyTime(t, "2026-10-01T00:00:20Z"), Text: "Comment.",
		Anchor: &displaymodel.HistoricalTreeAnchor{Document: &displaymodel.HistoricalTreeDocumentAnchor{Anchor: model.Anchor{
			ArtifactID: docstest.HistoryA1, BlockID: new("r-one"), MarkID: "m-lost", Version: 1, Quote: "echo",
		}}},
	})
	comment := "/nodes/" + strconv.Itoa(len(nodes)) + "/"
	specAbsent = append(specAbsent, "/view_of", "/tuples",
		comment+"rank", comment+"placement_seq", comment+"state", comment+"visibility", comment+"attributes", comment+"anchor/occurrence")

	eventless := displaymodel.HistoricalIssueTreeRead{
		Issue: "HIST-8", View: "spec", Version: 2,
		History: displaymodel.HistoricalTreeHistory{
			Content: contracts.HistoricalTreeContentMarkdown, Boundary: contracts.HistoricalTreeBoundaryNone, Membership: contracts.HistoricalTreeMembershipIncomplete,
			Incomplete: []displaymodel.HistoricalTreeIncomplete{
				{Part: contracts.HistoricalTreePartComments, Reason: contracts.HistoricalTreeReasonNoRecordingEvent},
				{Part: contracts.HistoricalTreePartContext, Reason: contracts.HistoricalTreeReasonNoRecordingEvent},
			},
		},
		Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(historyA8)}, Cursor: new("page 2 of HIST-8 spec at version 2"),
	}
	eventlessNodes, eventlessAbsent := historicalBlockNodes(t, docs.LegacyVersion{ArtifactID: uuid.MustParse(historyA8), Number: 2, RefKey: "HIST-8/spec", Markdown: historyA8MD}, "spec", 0)
	eventless.Nodes = eventlessNodes
	eventlessAbsent = append(eventlessAbsent, "/view_of", "/tuples", "/remaining", "/comments_before")

	file := displaymodel.HistoricalIssueTreeRead{
		Issue: "HIST-9", View: "plan", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentFile),
		Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(historyS9)}, Nodes: []displaymodel.HistoricalTreeNode{},
	}
	missing := displaymodel.HistoricalIssueTreeRead{
		Issue: "HIST-10", View: "spec", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMissing),
		Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(historyA10)}, Nodes: []displaymodel.HistoricalTreeNode{},
	}

	shapes, shapesAbsent := historicalEveryShape(t)
	return []historicalTreeExample{
		{name: "a1-spec-v1", answer: spec, absent: specAbsent},
		{name: "a8-spec-v2-page-1", answer: eventless, absent: eventlessAbsent},
		{name: "a9-plan-v1-file", answer: file, absent: []string{"/view_of", "/tuples"}},
		{name: "a10-spec-v1-missing", answer: missing, absent: []string{"/view_of", "/tuples"}},
		{name: "every-shape", answer: shapes, absent: shapesAbsent},
	}
}

func historicalEveryShape(t *testing.T) (displaymodel.HistoricalIssueTreeRead, []string) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	var absent []string
	leaveOut := func(index int, members ...string) {
		for _, member := range members {
			absent = append(absent, "/nodes/"+strconv.Itoa(index)+"/"+member)
		}
	}
	decision := displaymodel.HistoricalTreeNode{
		Kind: "block", ID: "HIST-4/spec#d-one", BlockID: "d-one", Supertag: "decision", Role: "query", Text: historyA4MD,
		Document: &displaymodel.HistoricalTreeDocument{ArtifactID: historyA4, Slug: "spec"},
		Decision: &displaymodel.HistoricalTreeDecision{
			Decision: displaymodel.Decision{
				BlockID: "d-one", Heading: "Keep café.", Ref: "dispatch://HIST-4/spec#b-d-one", Text: historyA4MD,
				TextSHA256: sha256Hex(historyA4MD), Kind: "agent", Unsure: true, Asks: []string{},
				Links: []model.DecisionLink{{
					FromBlock: "d-one", CreatedVersion: 1, CreatedAt: *historyTime(t, "2026-10-01T00:00:05Z"), Event: new(int64(7)),
					To: model.GraphNode{
						Kind: "block", ID: "HIST-1/spec#r-one", BlockID: "r-one", IssueKey: new("HIST-1"), Project: "HIST",
						Ref: "dispatch://HIST-1/spec#b-r-one", Document: "dispatch://HIST-1/spec", ChangedVersion: 1,
						Parent:        &model.NodeParent{Kind: "artifact", ID: docstest.HistoryA1, Ref: "dispatch://HIST-1/spec"},
						ParentVersion: new(1),
						Pin:           &model.BlockPin{Version: 1, Ref: "dispatch://HIST-1/spec#b-r-one@v1", Text: "Café 🧪 echo echo."},
					},
				}},
				ChangedVersion: 1, ChangedAt: historyTime(t, "2026-10-01T00:00:00Z"),
				Kept: &model.DecisionKeep{ArtifactID: historyA4, BlockID: "d-one", ChangedVersion: 1, KeptBy: "alice"},
			},
			Uncertainty: new("high"), UncertaintyReason: new("Need evidence."),
		},
	}
	leaveOut(0, historicalUnplaced...)
	leaveOut(0, "no_conversation", "decision/waiting_review", "decision/waiting_change", "decision/kept/kept_at",
		"decision/links/0/stale", "decision/links/0/changed_since_tie", "decision/links/0/to/made_by", "decision/links/0/to/made_at",
		"decision/links/0/to/changed_by", "decision/links/0/to/changed_at", "decision/links/0/to/state", "decision/links/0/to/visibility",
		"decision/links/0/to/pin/state")
	answered := displaymodel.HistoricalTreeNode{
		Kind: "ask", ID: historyQ, Supertag: "ask", Role: "query", Text: "Choose café?",
		Author: []model.Actor{{Kind: "session", ID: "asker"}}, MadeAt: historyTime(t, "2026-10-01T00:00:10Z"),
		Ask: &displaymodel.HistoricalTreeAsk{
			Options: []model.AskOption{{Label: "A"}, {Label: "B", Description: "The second."}}, Urgency: "med",
			Answer: new("B, exactly."), Selected: []string{"B"}, AnsweredBy: new("alice"),
			AnsweredAt: historyTime(t, "2026-10-01T00:01:00Z"),
		},
		Decision: &displaymodel.HistoricalTreeDecision{Decision: displaymodel.Decision{
			BlockID: "q-one", Heading: "Choose café?", Ref: "dispatch://HIST-4/ask/" + historyQ, Text: "Choose café?",
			TextSHA256: sha256Hex("Choose café?"), Kind: "person", Asks: []string{historyQ}, Links: []model.DecisionLink{},
		}},
		BlockAnchor: &displaymodel.HistoricalTreeBlockAnchor{ArtifactID: docstest.HistoryA1, BlockID: "r-one"},
	}
	leaveOut(1, "parent", "rank", "placement_seq", "state", "visibility", "attributes", "ask/options/0/id", "ask/options/1/id",
		"decision/changed_version", "decision/changed_at")
	declined := displaymodel.HistoricalTreeNode{
		Kind: "ask", ID: "80720000-0000-4000-8000-000000000103", Supertag: "ask", Role: "query", Text: "Choose again?",
		Ask: &displaymodel.HistoricalTreeAsk{},
	}
	leaveOut(2, historicalUnplaced...)
	leaveOut(2, "ask/options", "ask/urgency", "ask/multiple")
	result := displaymodel.HistoricalTreeNode{
		Kind: "result", ID: historyZ, Supertag: "result", Issue: "HIST-3", Role: "context", Text: "ok",
		Parent: &displaymodel.HistoricalTreeParent{Kind: "block", ID: "HIST-3/verification-md#c-one", Supertag: "check", FirstLine: "Pass café.", Issue: "HIST-3"},
		Author: []model.Actor{{Kind: "session", ID: "tester"}}, MadeAt: historyTime(t, "2026-10-01T00:00:40Z"),
		Attributes: map[string]string{
			"surface": "api", "run": "printf ok", "observed": "ok", "commit": "1111111111111111111111111111111111111111",
			"role": "tester", "failed": "0", "skipped": "0", "excluded": "0", "negative_control": "print bad",
			"check_version": "1", "check_sha256": historyKSum, "verdict": "pass",
		},
		Result: &displaymodel.HistoricalTreeResult{
			Verdict: "pass", CheckVersion: 1, CheckSHA256: historyKSum,
			Retracted: &model.CheckResultRetracted{Reason: "wrong environment", Actor: alice, CreatedAt: *historyTime(t, "2026-10-01T00:03:00Z")},
		},
	}
	leaveOut(3, "rank", "placement_seq", "state", "visibility")
	check := displaymodel.HistoricalTreeNode{
		Kind: "block", ID: "HIST-3/verification-md#c-one", BlockID: "c-one", Supertag: "check", Issue: "HIST-3", Role: "context",
		Text:     strings.TrimSuffix(historyA3MD, "\n"),
		Document: &displaymodel.HistoricalTreeDocument{ArtifactID: historyA3, Slug: "verification-md"},
		Check:    &displaymodel.HistoricalTreeCheck{TextSHA256: historyKSum, ChangedVersion: 1},
	}
	leaveOut(4, historicalUnplaced...)
	leaveOut(4, "no_conversation")
	task := displaymodel.HistoricalTreeNode{
		Kind: "block", ID: "HIST-2/plan-md#t2", BlockID: "t2", Supertag: "plan_task", Issue: "HIST-2", Role: "context",
		Text:     ":::plan_task{#t2 parent=\"dispatch://HIST-2/artifact/plan-md#b-t1\" needs=\"dispatch://HIST-2/artifact/plan-md#b-t1\"}\nCheck.\n:::",
		Document: &displaymodel.HistoricalTreeDocument{ArtifactID: historyA2, Slug: "plan-md", Position: 2},
		Plan: &displaymodel.HistoricalTreePlan{
			Needs: []displaymodel.HistoricalTreeNeed{{Kind: "block", ID: "HIST-2/plan-md#t1"}, {Kind: "issue", ID: "HIST-9", Half: "done"}},
			Size:  "8h", Skills: []string{"go"}, Docs: []string{},
		},
	}
	leaveOut(5, historicalUnplaced...)
	leaveOut(5, "no_conversation", "plan/position", "plan/cycle")
	issue := displaymodel.HistoricalTreeNode{
		Kind: "issue", ID: "HIST-2", Supertag: "issue", Issue: "HIST-2", Role: "context", Text: "History two",
		Rank: new("V"), PlacementSeq: new(int64(42)), Author: []model.Actor{{Kind: "user", ID: "alice", Proven: true}},
		State: "live", Visibility: "project", MadeAt: historyTime(t, "2026-09-30T12:00:00Z"), Attributes: map[string]string{},
		Plan: &displaymodel.HistoricalTreePlan{
			Position: new(0), Needs: []displaymodel.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{},
			Start: &displaymodel.HistoricalTreePlan{Position: new(1), Needs: []displaymodel.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{}},
			Done:  &displaymodel.HistoricalTreePlan{Needs: []displaymodel.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{}},
		},
		HistoricalTreeIssue: &displaymodel.HistoricalTreeIssue{
			Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(historyS2), Plan: new(historyA2)},
		},
	}
	leaveOut(6, "view_of", "plan/done/position", "plan/done/cycle")
	orphaned := displaymodel.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000301", Supertag: "comment", Role: "context", Text: "Comment.",
		Parent: &displaymodel.HistoricalTreeParent{
			Kind: "block", ID: "HIST-5/spec#r-mark", Supertag: "requirement", Issue: "HIST-5",
			FirstLine: "echo <span data-proof=\"comment\" data-id=\"m-second\" data-by=\"user:alice\">echo</span> café.",
		},
		Author: []model.Actor{{
			Kind: "session", ID: "messenger", Owner: new("alice"), Service: new("system:serviceaccount:legion:messenger"),
			Project: new("HIST"), Proven: true,
			Origin: &model.ActorOrigin{Host: "box", Machine: "machine-1", Cwd: "/work", Tmux: "main", Pane: "%1", SessionTitle: "First title"},
		}},
		MadeAt: historyTime(t, "2026-10-01T00:00:30Z"), EditedAt: historyTime(t, "2026-10-01T00:05:00Z"),
		Anchor: &displaymodel.HistoricalTreeAnchor{Document: &displaymodel.HistoricalTreeDocumentAnchor{
			Anchor:          model.Anchor{ArtifactID: historyA5, BlockID: new("r-mark"), MarkID: "m-second", Version: 1, Quote: "echo", Orphaned: true},
			ContainerNodeID: "HIST-5/spec#r-mark",
		}},
	}
	leaveOut(7, "rank", "placement_seq", "state", "visibility", "attributes")
	finding := "lens/80720000-0000-4000-8000-000000000501#b1"
	deleted := displaymodel.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000302", Supertag: "comment", Role: "context",
		Author: []model.Actor{{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{
			Session: "historical-session", SessionProven: true, TokenID: "token-1", TokenName: "laptop", Scopes: []string{"person", "approve"},
		}}},
		MadeAt: historyTime(t, "2026-10-01T00:00:35Z"), DeletedAt: historyTime(t, "2026-10-01T00:04:00Z"), DeletedBy: &alice,
		Anchor: &displaymodel.HistoricalTreeAnchor{Node: &displaymodel.HistoricalTreeNodeAnchor{
			Node: displaymodel.HistoricalTreeAnchorNode{Kind: "block", ID: finding}, Quote: "risk words",
			Segments: []displaymodel.HistoricalTreeSegment{{Block: finding, From: 0, To: 10}},
		}},
	}
	leaveOut(8, "parent", "rank", "placement_seq", "state", "visibility", "attributes", "anchor/node/state")
	session := displaymodel.HistoricalTreeNode{
		Kind: "session", ID: "historical-session", Supertag: "session", Role: "context", Title: new("First title"),
	}
	leaveOut(9, historicalUnplaced...)
	leaveOut(9, "text")

	return displaymodel.HistoricalIssueTreeRead{
		Issue: "HIST-4", View: "decisions", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMarkdown),
		Documents: &displaymodel.HistoricalTreeDocuments{Spec: new(historyA4)},
		Nodes:     []displaymodel.HistoricalTreeNode{decision, answered, declined, result, check, task, issue, orphaned, deleted, session},
		Tuples: []displaymodel.HistoricalTreeTuple{{
			Kind: "part_of", From: displaymodel.HistoricalTreeEnd{Kind: "block", ID: "HIST-2/plan-md#t2"}, To: displaymodel.HistoricalTreeEnd{Kind: "issue", ID: "HIST-2"},
		}},
		Cursor: new("page 2 of HIST-4 decisions at version 1"), Remaining: new(3),
		CommentsBefore: new("2026-10-01T00:00:30.000000Z,80720000-0000-4000-8000-000000000301"),
	}, absent
}

// The Go encoding of five example answers of the issue tree at a stored version is written into
// packages/contracts/fixtures/historical-tree/, and those fixtures hold the client's schema to what
// the Go types write. The examples' projection-only block identities are refused by the decoder of
// every node route's address, so no write reaches a node through one, while a store address beside
// them decodes.
func TestHistoricalTreeFieldInventory(t *testing.T) {
	t.Parallel()
	examples := historicalTreeExamples(t)

	t.Run("fixtures", func(t *testing.T) {
		for _, example := range examples {
			full, err := json.Marshal(example.answer)
			if err != nil {
				t.Fatalf("encode %s: %v", example.name, err)
			}
			body, err := asof.OmitAbsent(full, example.absent)
			if err != nil {
				t.Fatalf("leave out the absent members of %s: %v", example.name, err)
			}
			encoded, err := json.Marshal(struct {
				Header string          `json:"header"`
				Body   json.RawMessage `json:"body"`
			}{Header: asof.HeaderValue(example.absent), Body: body})
			if err != nil {
				t.Fatalf("encode the fixture of %s: %v", example.name, err)
			}
			requireCommittedFixture(t, historicalTreeFixtures, example.name+".json", encoded, bytes.Equal)
		}
	})

	t.Run("projection ids name no mutable node", func(t *testing.T) {
		projection := regexp.MustCompile(contracts.HistoryProjectionIDPattern)
		projected, addressed := 0, 0
		for _, example := range examples {
			for _, node := range example.answer.Nodes {
				_, _, decoded := decodeNodeAddress(node.ID)
				switch {
				case projection.MatchString(node.ID):
					projected++
					if decoded {
						t.Errorf("%s: the projection-only id %q decodes as the address of a node a write could reach", example.name, node.ID)
					}
				case strings.Contains(node.ID, "#"):
					addressed++
					if !decoded {
						t.Errorf("%s: the store address %q does not decode, so this row would pass for want of decoding any", example.name, node.ID)
					}
				}
			}
		}
		if projected == 0 || addressed == 0 {
			t.Fatalf("the examples hold %d projection-only ids and %d store addresses of blocks, want some of each", projected, addressed)
		}
	})
}
