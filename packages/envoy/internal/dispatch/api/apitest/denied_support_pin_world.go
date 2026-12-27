package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	DeniedSupportPinAlice          = "alice@example.com"
	DeniedSupportPinBob            = "bob@example.com"
	DeniedSupportPinPublicProject  = "ACME"
	DeniedSupportPinPrivateProject = "PRIV"
	DeniedSupportPinRequestShape   = "single_block"
)

type DeniedSupportPinClause string

const (
	DeniedSupportPinClauseLostPin         DeniedSupportPinClause = "lost_pin"
	DeniedSupportPinClauseReplacedVersion DeniedSupportPinClause = "replaced_version"
	DeniedSupportPinClauseAddedPin        DeniedSupportPinClause = "added_pin"
)

type DeniedSupportPinShape string

const (
	DeniedSupportPinShapeLostPinNoRemoval      DeniedSupportPinShape = "lost_pin_no_removal"
	DeniedSupportPinShapeLostPinNoIndexedBelow DeniedSupportPinShape = "lost_pin_no_indexed_below"
	DeniedSupportPinShapeReplacedVersion       DeniedSupportPinShape = "replaced_version"
	DeniedSupportPinShapeAddedPin              DeniedSupportPinShape = "added_pin"
)

type DeniedSupportKind string

const (
	DeniedSupportProjectDenied  DeniedSupportKind = "project_denied"
	DeniedSupportAuthorReserved DeniedSupportKind = "author_reserved"
)

var DeniedSupportPinKinds = []string{
	graphstore.KindRisk,
	graphstore.KindLens,
	graphstore.KindLensBlock,
}

var deniedSupportPinAPIVersions = []string{"v1", "v2"}

var deniedSupportPinSurfaces = []string{"header", "details"}

var deniedSupportPinPageSizes = []int{20, 1}

var deniedSupportPinNodeKinds = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue", "lens",
	"lens_block", "lens_kind", "message", "message_block", "page", "person", "result", "risk", "role", "session",
}

var deniedSupportPinEpoch = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type DeniedSupportPinWorld struct {
	Index  int                    `json:"index"`
	Shape  DeniedSupportPinShape  `json:"shape"`
	Clause DeniedSupportPinClause `json:"clause"`
	Denial DeniedSupportKind      `json:"denial"`
}

var DeniedSupportPinWorlds = []DeniedSupportPinWorld{
	{Index: 1, Shape: DeniedSupportPinShapeLostPinNoRemoval, Clause: DeniedSupportPinClauseLostPin, Denial: DeniedSupportProjectDenied},
	{Index: 2, Shape: DeniedSupportPinShapeLostPinNoRemoval, Clause: DeniedSupportPinClauseLostPin, Denial: DeniedSupportAuthorReserved},
	{Index: 3, Shape: DeniedSupportPinShapeLostPinNoIndexedBelow, Clause: DeniedSupportPinClauseLostPin, Denial: DeniedSupportProjectDenied},
	{Index: 4, Shape: DeniedSupportPinShapeLostPinNoIndexedBelow, Clause: DeniedSupportPinClauseLostPin, Denial: DeniedSupportAuthorReserved},
	{Index: 5, Shape: DeniedSupportPinShapeReplacedVersion, Clause: DeniedSupportPinClauseReplacedVersion, Denial: DeniedSupportProjectDenied},
	{Index: 6, Shape: DeniedSupportPinShapeReplacedVersion, Clause: DeniedSupportPinClauseReplacedVersion, Denial: DeniedSupportAuthorReserved},
	{Index: 7, Shape: DeniedSupportPinShapeAddedPin, Clause: DeniedSupportPinClauseAddedPin, Denial: DeniedSupportProjectDenied},
	{Index: 8, Shape: DeniedSupportPinShapeAddedPin, Clause: DeniedSupportPinClauseAddedPin, Denial: DeniedSupportAuthorReserved},
}

func DeniedSupportPinWorldNamed(shape DeniedSupportPinShape, denial DeniedSupportKind) DeniedSupportPinWorld {
	for _, world := range DeniedSupportPinWorlds {
		if world.Shape == shape && world.Denial == denial {
			return world
		}
	}
	panic(fmt.Sprintf("unknown denied-support pin world (%s, %s)", shape, denial))
}

func (w DeniedSupportPinWorld) Name() string {
	return string(w.Shape) + "__" + string(w.Denial)
}

func (w DeniedSupportPinWorld) TargetIssue() string {
	return fmt.Sprintf("%s-%d", DeniedSupportPinPublicProject, w.Index*10+1)
}

func (w DeniedSupportPinWorld) HomeIssue() string {
	return fmt.Sprintf("%s-%d", DeniedSupportPinPublicProject, w.Index*10+2)
}

func (w DeniedSupportPinWorld) AwayProject() string {
	if w.Denial == DeniedSupportProjectDenied {
		return DeniedSupportPinPrivateProject
	}
	return DeniedSupportPinPublicProject
}

func (w DeniedSupportPinWorld) AwayIssue() string {
	return fmt.Sprintf("%s-%d", w.AwayProject(), w.Index*10+3)
}

func (w DeniedSupportPinWorld) Slug() string {
	return fmt.Sprintf("pin-%d-md", w.Index)
}

func (w DeniedSupportPinWorld) NamedDocRefKey() string {
	return w.HomeIssue() + "/" + w.Slug()
}

func (w DeniedSupportPinWorld) Endpoint() string {
	return w.NamedDocRefKey() + "#b1"
}

func (w DeniedSupportPinWorld) AwayRefKey() string {
	return w.AwayIssue() + "/" + w.Slug()
}

func (w DeniedSupportPinWorld) AwayAddress() string {
	return w.AwayRefKey() + "#b1"
}

func (w DeniedSupportPinWorld) SupportDocID() string {
	return fmt.Sprintf("72840000-%04d-4000-8000-000000000001", w.Index)
}

func (w DeniedSupportPinWorld) NamedDocID() string {
	return fmt.Sprintf("72840000-%04d-4000-8000-000000000002", w.Index)
}

func (w DeniedSupportPinWorld) RiskID() string {
	return fmt.Sprintf("72840000-%04d-4000-8000-000000000011", w.Index)
}

func (w DeniedSupportPinWorld) LensID() string {
	return fmt.Sprintf("72840000-%04d-4000-8000-000000000012", w.Index)
}

func (w DeniedSupportPinWorld) FindingLensID() string {
	return fmt.Sprintf("72840000-%04d-4000-8000-000000000013", w.Index)
}

func (w DeniedSupportPinWorld) FindingID() string {
	return graphstore.FindingID(w.FindingLensID(), "f1")
}

func (w DeniedSupportPinWorld) ItemID(kind string) string {
	switch kind {
	case graphstore.KindRisk:
		return w.RiskID()
	case graphstore.KindLens:
		return w.LensID()
	case graphstore.KindLensBlock:
		return w.FindingID()
	default:
		panic("unexpected reasoning kind: " + kind)
	}
}

func (w DeniedSupportPinWorld) ExpectedPinnedRef(version int) string {
	return fmt.Sprintf("dispatch://%s/artifact/%s#b-b1@v%d", w.HomeIssue(), w.Slug(), version)
}

func (w DeniedSupportPinWorld) at(minute int) time.Time {
	return deniedSupportPinEpoch.Add(time.Duration(w.Index)*time.Hour + time.Duration(minute)*time.Minute)
}

func DeniedSupportPinEdgeKinds() []string {
	return append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

func DeniedSupportPinReferenceRowsQuery(reference, surface string) url.Values {
	return url.Values{
		"to":        {reference},
		"surface":   {surface},
		"kind":      {strings.Join(DeniedSupportPinEdgeKinds(), ",")},
		"node_kind": {strings.Join(deniedSupportPinNodeKinds, ",")},
	}
}

type DeniedSupportPinFacts struct {
	World                              string  `json:"world"`
	Visible                            bool    `json:"visible"`
	SupportBlockRows                   int     `json:"support_block_rows"`
	SupportLegacyAddress               string  `json:"support_legacy_address,omitempty"`
	SupportCurrentAddress              string  `json:"support_current_address,omitempty"`
	SupportProject                     string  `json:"support_project,omitempty"`
	SupportProjectVisibility           string  `json:"support_project_visibility,omitempty"`
	BobInSupportProjectAccess          bool    `json:"bob_in_support_project_access"`
	SupportCurrentNodePresent          bool    `json:"support_current_node_present"`
	SupportCurrentNodeVisibility       string  `json:"support_current_node_visibility,omitempty"`
	SupportCurrentNodeMadeBy           string  `json:"support_current_node_made_by,omitempty"`
	EndpointNodePresent                bool    `json:"endpoint_node_present"`
	EndpointNodeState                  string  `json:"endpoint_node_state,omitempty"`
	EndpointNodeVisibility             string  `json:"endpoint_node_visibility,omitempty"`
	EndpointNodeMadeBy                 string  `json:"endpoint_node_made_by,omitempty"`
	NamedDocRefKey                     string  `json:"named_doc_ref_key"`
	NamedDocProject                    string  `json:"named_doc_project"`
	NamedDocProjectVisibility          string  `json:"named_doc_project_visibility"`
	NamedDocNodePresent                bool    `json:"named_doc_node_present"`
	NamedDocNodeVisibility             string  `json:"named_doc_node_visibility,omitempty"`
	NamedDocRetired                    bool    `json:"named_doc_retired"`
	NamedDocLastVersion                int     `json:"named_doc_last_version"`
	NamedDocLatestRemovalVersion       *int    `json:"named_doc_latest_removal_version"`
	NamedDocHighestIndexedBelowRemoval *int    `json:"named_doc_highest_indexed_below_removal"`
	NamedDocRemovedBlockPin            *int    `json:"named_doc_removed_block_pin"`
	NamedDocCurrentBlockRows           int     `json:"named_doc_current_block_rows"`
	ReasoningItemsPlaced               int     `json:"reasoning_items_placed"`
	ReasoningItemsMentioningTarget     int     `json:"reasoning_items_mentioning_target"`
	LiveObjectNodes                    int     `json:"live_object_nodes"`
	AliceMemberKind                    string  `json:"alice_member_kind"`
	BobMemberKind                      string  `json:"bob_member_kind"`
	PrivateProjectOwner                *string `json:"private_project_owner"`
}

type DeniedSupportPinSeed struct {
	World   DeniedSupportPinWorld `json:"world"`
	Visible bool                  `json:"visible"`
	Facts   DeniedSupportPinFacts `json:"facts"`
}

func SeedAllDeniedSupportPinWorlds(t testing.TB, pool *store.Pool, origins text.Origins, visible bool) map[string]DeniedSupportPinSeed {
	t.Helper()
	seeds := make(map[string]DeniedSupportPinSeed, len(DeniedSupportPinWorlds))
	for _, world := range DeniedSupportPinWorlds {
		seeds[world.Name()] = SeedDeniedSupportPinWorld(t, pool, origins, world, visible)
	}
	return seeds
}

func SeedDeniedSupportPinWorld(t testing.TB, pool *store.Pool, origins text.Origins, world DeniedSupportPinWorld, visible bool) DeniedSupportPinSeed {
	t.Helper()
	ctx := context.Background()
	aliceActor := model.Actor{Kind: "user", ID: DeniedSupportPinAlice}
	aliceJSON, err := json.Marshal(aliceActor)
	if err != nil {
		t.Fatalf("encode alice actor: %v", err)
	}
	aliceAuthorsJSON, err := json.Marshal([]model.Actor{aliceActor})
	if err != nil {
		t.Fatalf("encode alice authors: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed transaction for %s (visible=%t): %v", world.Name(), visible, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	form, err := versions.ReadForm(ctx, tx)
	if err != nil {
		t.Fatalf("read artifact version form for %s: %v", world.Name(), err)
	}

	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s (%s, visible=%t): %v", what, world.Name(), visible, err)
		}
	}

	exec("seed people", `
		insert into people (email, member_kind)
		values ($1, 'full'), ($2, 'full')
		on conflict (email) do update set member_kind = 'full'
	`, DeniedSupportPinAlice, DeniedSupportPinBob)

	exec("seed projects", `
		insert into projects (key, name, default_assignee, owner, visibility, created_at)
		values
			($1, 'ACME project', $3, null, 'public', $4),
			($2, 'PRIV project', $3, $3, 'private', $4)
		on conflict (key) do nothing
	`, DeniedSupportPinPublicProject, DeniedSupportPinPrivateProject, DeniedSupportPinAlice, deniedSupportPinEpoch)

	seedIssue := func(key, project string, number int, at time.Time) {
		exec("seed issue "+key, `
			insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			values ($1, $2, $3, $4, $5::jsonb, $6, $7, $7)
		`, key, project, number, "Issue "+key, aliceJSON, fmt.Sprintf("U%03d", number), at)
	}
	seedIssue(world.TargetIssue(), DeniedSupportPinPublicProject, world.Index*10+1, world.at(0))
	seedIssue(world.HomeIssue(), DeniedSupportPinPublicProject, world.Index*10+2, world.at(1))
	seedIssue(world.AwayIssue(), world.AwayProject(), world.Index*10+3, world.at(2))

	indexDoc := func(docID string, version int, at time.Time, paragraph string) {
		t.Helper()
		var blocks []model.ArtifactBlock
		if paragraph != "" {
			blocks = []model.ArtifactBlock{{ID: "b1", Type: "paragraph", From: 0, To: len(paragraph)}}
		}
		located := text.ExtractAt(paragraph, origins)
		_, won, stated, err := refs.IndexBlocks(ctx, tx, form, docID, version, at, paragraph, blocks, located, nil, origins, refs.TypedFacts{})
		if err != nil || !won {
			t.Fatalf("index version %d of %s (won=%t): %v", version, docID, won, err)
		}
		if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
			t.Fatalf("record graph facts for version %d of %s: %v", version, docID, err)
		}
	}

	if !visible {
		exec("insert support document M", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
			values ($1::uuid, $2, $3, $4, $4, 'doc', $5::jsonb, $6)
		`, world.SupportDocID(), world.HomeIssue(), DeniedSupportPinPublicProject, world.Slug(), aliceJSON, world.at(10))
		// Keep markdown NULL on seeded version rows so background block-index triggers never rewrite the fixture.
		exec("insert support document M version 1", `
			insert into artifact_versions (artifact_id, number, authors, created_at)
			values ($1::uuid, 1, $2::jsonb, $3)
		`, world.SupportDocID(), aliceAuthorsJSON, world.at(10))
		indexDoc(world.SupportDocID(), 1, world.at(10), "A supporting note.\n")

		if world.Denial == DeniedSupportProjectDenied {
			exec("move support document M to private project", `
				update artifacts set issue_key = $2, project_key = $3 where id = $1::uuid
			`, world.SupportDocID(), world.AwayIssue(), world.AwayProject())
		} else {
			exec("move support document M within ACME", `
				update artifacts set issue_key = $2 where id = $1::uuid
			`, world.SupportDocID(), world.AwayIssue())
		}

		exec("insert support document M version 2", `
			insert into artifact_versions (artifact_id, number, authors, created_at)
			values ($1::uuid, 2, $2::jsonb, $3)
		`, world.SupportDocID(), aliceAuthorsJSON, world.at(11))
		indexDoc(world.SupportDocID(), 2, world.at(11), "A supporting note, moved.\n")

		if world.Denial == DeniedSupportAuthorReserved {
			if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
				Kind:        refs.BlockNodeKind,
				ID:          world.AwayAddress(),
				Supertag:    refs.BlockNodeKind,
				State:       graphstore.StateLive,
				MadeAt:      world.at(12),
				MadeBy:      aliceActor,
				SourceEvent: graphstore.NoEvent,
			}); err != nil {
				t.Fatalf("reserve M current address %s for alice: %v", world.AwayAddress(), err)
			}
			exec("set author on M current address", `
				update graph_nodes set made_by = $2::jsonb where kind = $3 and id = $1
			`, world.AwayAddress(), aliceJSON, refs.BlockNodeKind)
		}
	}

	exec("insert named document D", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1::uuid, $2, $3, $4, $4, 'doc', $5::jsonb, $6)
	`, world.NamedDocID(), world.HomeIssue(), DeniedSupportPinPublicProject, world.Slug(), aliceJSON, world.at(20))
	exec("insert named document D versions 1 and 2", `
		insert into artifact_versions (artifact_id, number, authors, created_at)
		values ($1::uuid, 1, $2::jsonb, $3), ($1::uuid, 2, $2::jsonb, $4)
	`, world.NamedDocID(), aliceAuthorsJSON, world.at(20), world.at(21))

	switch world.Shape {
	case DeniedSupportPinShapeLostPinNoRemoval:
		exec("retire named document D", `
			insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
			values ($1::uuid, $2, $2)
		`, world.NamedDocID(), world.at(22))
	case DeniedSupportPinShapeLostPinNoIndexedBelow:
		exec("record removal of b1 at v2 with no earlier indexed version", `
			insert into document_block_texts (artifact_id, block_id, version, text)
			values ($1::uuid, 'b1', 2, null)
		`, world.NamedDocID())
		exec("record version 2 indexed on D with no lower indexed version", `
			insert into document_indexed_versions (artifact_id, version)
			values ($1::uuid, 2)
		`, world.NamedDocID())
		exec("retire named document D", `
			insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
			values ($1::uuid, $2, $2)
		`, world.NamedDocID(), world.at(22))
	case DeniedSupportPinShapeReplacedVersion:
		indexDoc(world.NamedDocID(), 1, world.at(20), "A named block.\n")
		indexDoc(world.NamedDocID(), 2, world.at(21), "")
		exec("retire named document D", `
			insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
			values ($1::uuid, $2, $2)
		`, world.NamedDocID(), world.at(22))
	case DeniedSupportPinShapeAddedPin:
		indexDoc(world.NamedDocID(), 1, world.at(20), "A named block.\n")
		indexDoc(world.NamedDocID(), 2, world.at(21), "")
	default:
		t.Fatalf("unexpected shape %q", world.Shape)
	}

	riskAttrs, err := json.Marshal(map[string]string{graphstore.AttributeHeading: "Risk for " + world.Name()})
	if err != nil {
		t.Fatalf("encode risk attributes: %v", err)
	}
	exec("seed risk node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, $5::jsonb, $6, $7::jsonb, $8, $9)
	`, graphstore.KindRisk, world.RiskID(), graphstore.VisibilityProject, graphstore.StateLive, riskAttrs, world.at(30), aliceJSON, graphstore.NoEvent, DeniedSupportPinPublicProject)
	exec("place risk at E", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8)
	`, graphstore.KindRisk, world.RiskID(), graphstore.TuplePartOf, refs.BlockNodeKind, world.Endpoint(), world.at(30), aliceJSON, graphstore.NoEvent)
	exec("mention target from risk", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at)
		values ($1, $2, 'issue', $3, 'mentions', $4)
	`, graphstore.KindRisk, world.RiskID(), world.TargetIssue(), world.at(30))

	lensAttrs, err := json.Marshal(map[string]string{graphstore.AttributeVerdict: "Lens for " + world.Name()})
	if err != nil {
		t.Fatalf("encode lens attributes: %v", err)
	}
	exec("seed lens node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, $5::jsonb, $6, $7::jsonb, $8, $9)
	`, graphstore.KindLens, world.LensID(), graphstore.VisibilityProject, graphstore.StateLive, lensAttrs, world.at(31), aliceJSON, graphstore.NoEvent, DeniedSupportPinPublicProject)
	exec("place lens at E", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8)
	`, graphstore.KindLens, world.LensID(), graphstore.TuplePartOf, refs.BlockNodeKind, world.Endpoint(), world.at(31), aliceJSON, graphstore.NoEvent)
	exec("mention target from lens", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at)
		values ($1, $2, 'issue', $3, 'mentions', $4)
	`, graphstore.KindLens, world.LensID(), world.TargetIssue(), world.at(31))

	storedFindingKind := refs.StoredKindOf(graphstore.KindLensBlock)
	exec("seed finding parent lens node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, '{}'::jsonb, $5, $6::jsonb, $7, $8)
	`, graphstore.KindLens, world.FindingLensID(), graphstore.VisibilityProject, graphstore.StateLive, world.at(32), aliceJSON, graphstore.NoEvent, DeniedSupportPinPublicProject)
	exec("seed finding node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, '{}'::jsonb, $5, $6::jsonb, $7, $8)
	`, storedFindingKind, world.FindingID(), graphstore.VisibilityProject, graphstore.StateLive, world.at(32), aliceJSON, graphstore.NoEvent, DeniedSupportPinPublicProject)
	exec("seed finding text", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8)
	`, storedFindingKind, world.FindingID(), graphstore.AttributeText, graphstore.KindValue, "Finding for "+world.Name(), world.at(32), aliceJSON, graphstore.NoEvent)
	exec("place finding at E", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8)
	`, storedFindingKind, world.FindingID(), graphstore.TuplePartOf, refs.BlockNodeKind, world.Endpoint(), world.at(32), aliceJSON, graphstore.NoEvent)
	exec("mention target from finding", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at)
		values ($1, $2, 'issue', $3, 'mentions', $4)
	`, graphstore.KindLensBlock, world.FindingID(), world.TargetIssue(), world.at(32))

	// A route writes the node of each issue and live document it creates; graphcensus's projects
	// backfill writes any that are missing on a running server, which would race this fixture.
	objectNodes := []graphstore.Node{
		graphstore.IssueNode(world.TargetIssue(), DeniedSupportPinPublicProject, aliceActor, world.at(0)),
		graphstore.IssueNode(world.HomeIssue(), DeniedSupportPinPublicProject, aliceActor, world.at(1)),
		graphstore.IssueNode(world.AwayIssue(), world.AwayProject(), aliceActor, world.at(2)),
	}
	if !visible {
		objectNodes = append(objectNodes, graphstore.ArtifactNode(world.AwayRefKey(), world.AwayProject(), "", aliceActor, world.at(10)))
	}
	if world.Shape == DeniedSupportPinShapeAddedPin {
		objectNodes = append(objectNodes, graphstore.ArtifactNode(world.NamedDocRefKey(), DeniedSupportPinPublicProject, "", aliceActor, world.at(20)))
	}
	if err := graphstore.Write(ctx, tx, objectNodes, nil); err != nil {
		t.Fatalf("write the issue and document nodes of %s (visible=%t): %v", world.Name(), visible, err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed for %s (visible=%t): %v", world.Name(), visible, err)
	}

	facts := VerifyDeniedSupportPinSeedFacts(t, pool, world, visible)
	return DeniedSupportPinSeed{World: world, Visible: visible, Facts: facts}
}

func VerifyDeniedSupportPinSeedFacts(t testing.TB, pool *store.Pool, world DeniedSupportPinWorld, visible bool) DeniedSupportPinFacts {
	t.Helper()
	ctx := context.Background()
	facts := DeniedSupportPinFacts{World: world.Name(), Visible: visible}

	if err := pool.QueryRow(ctx, `
		select
			(select member_kind from people where email = $1),
			(select member_kind from people where email = $2),
			(select owner from projects where key = $3)
	`, DeniedSupportPinAlice, DeniedSupportPinBob, DeniedSupportPinPrivateProject).
		Scan(&facts.AliceMemberKind, &facts.BobMemberKind, &facts.PrivateProjectOwner); err != nil {
		t.Fatalf("verify people and private project (%s, visible=%t): %v", world.Name(), visible, err)
	}
	if facts.AliceMemberKind != "full" || facts.BobMemberKind != "full" {
		t.Fatalf("%s (visible=%t): member kinds = (%q, %q), want (full, full)", world.Name(), visible, facts.AliceMemberKind, facts.BobMemberKind)
	}
	if facts.PrivateProjectOwner == nil || *facts.PrivateProjectOwner != DeniedSupportPinAlice {
		t.Fatalf("%s (visible=%t): PRIV owner = %v, want %q", world.Name(), visible, facts.PrivateProjectOwner, DeniedSupportPinAlice)
	}

	if err := pool.QueryRow(ctx, `select count(*) from document_blocks where artifact_id = $1::uuid`, world.SupportDocID()).
		Scan(&facts.SupportBlockRows); err != nil {
		t.Fatalf("verify support block count (%s, visible=%t): %v", world.Name(), visible, err)
	}

	if visible {
		if facts.SupportBlockRows != 0 {
			t.Fatalf("%s (visible): support document M has %d document_blocks rows, want 0", world.Name(), facts.SupportBlockRows)
		}
		var supportArtifacts int
		if err := pool.QueryRow(ctx, `select count(*) from artifacts where id = $1::uuid`, world.SupportDocID()).Scan(&supportArtifacts); err != nil {
			t.Fatalf("verify support artifact absence (%s, visible): %v", world.Name(), err)
		}
		if supportArtifacts != 0 {
			t.Fatalf("%s (visible): support document M has %d artifacts rows, want 0", world.Name(), supportArtifacts)
		}
	} else {
		if facts.SupportBlockRows != 1 {
			t.Fatalf("%s (full): support document M has %d document_blocks rows, want 1", world.Name(), facts.SupportBlockRows)
		}
		if err := pool.QueryRow(ctx, `
			select b.node_id, coalesce(b.node_address, b.node_id), a.project_key, p.visibility,
			       exists (select 1 from project_access pa where pa.project_key = a.project_key and pa.principal_kind = 'person' and pa.principal = $2)
			from document_blocks b
			join artifacts a on a.id = b.artifact_id
			join projects p on p.key = a.project_key
			where b.artifact_id = $1::uuid and b.block_id = 'b1'
		`, world.SupportDocID(), DeniedSupportPinBob).Scan(
			&facts.SupportLegacyAddress, &facts.SupportCurrentAddress,
			&facts.SupportProject, &facts.SupportProjectVisibility, &facts.BobInSupportProjectAccess,
		); err != nil {
			t.Fatalf("verify support block row (%s, full): %v", world.Name(), err)
		}
		if facts.SupportLegacyAddress != world.Endpoint() {
			t.Fatalf("%s (full): M legacy node_id = %q, want %q", world.Name(), facts.SupportLegacyAddress, world.Endpoint())
		}
		if facts.SupportCurrentAddress != world.AwayAddress() || facts.SupportCurrentAddress == world.Endpoint() {
			t.Fatalf("%s (full): M current address = %q, want %q (distinct from %q)", world.Name(), facts.SupportCurrentAddress, world.AwayAddress(), world.Endpoint())
		}
		if facts.SupportProject != world.AwayProject() {
			t.Fatalf("%s (full): M project = %q, want %q", world.Name(), facts.SupportProject, world.AwayProject())
		}
		if facts.BobInSupportProjectAccess {
			t.Fatalf("%s (full): bob must not appear in project_access for %s", world.Name(), facts.SupportProject)
		}
		wantProjVis := "public"
		if world.Denial == DeniedSupportProjectDenied {
			wantProjVis = "private"
		}
		if facts.SupportProjectVisibility != wantProjVis {
			t.Fatalf("%s (full): M project visibility = %q, want %q", world.Name(), facts.SupportProjectVisibility, wantProjVis)
		}

		var curVis, curAuthor string
		err := pool.QueryRow(ctx, `
			select visibility, coalesce(made_by->>'id', '')
			from graph_nodes
			where kind = $1 and id = $2
		`, refs.BlockNodeKind, facts.SupportCurrentAddress).Scan(&curVis, &curAuthor)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			facts.SupportCurrentNodePresent = false
		case err != nil:
			t.Fatalf("verify M current graph_nodes row (%s, full): %v", world.Name(), err)
		default:
			facts.SupportCurrentNodePresent = true
			facts.SupportCurrentNodeVisibility = curVis
			facts.SupportCurrentNodeMadeBy = curAuthor
		}
		if !facts.SupportCurrentNodePresent {
			t.Fatalf("%s (full): missing graph_nodes row at M current address %s", world.Name(), facts.SupportCurrentAddress)
		}
		if world.Denial == DeniedSupportAuthorReserved {
			if facts.SupportCurrentNodeVisibility != graphstore.VisibilityAuthor || facts.SupportCurrentNodeMadeBy != DeniedSupportPinAlice {
				t.Fatalf("%s (full): M current node = (visibility=%q, made_by=%q), want (author, %q)",
					world.Name(), facts.SupportCurrentNodeVisibility, facts.SupportCurrentNodeMadeBy, DeniedSupportPinAlice)
			}
		} else if facts.SupportCurrentNodeVisibility != graphstore.VisibilityProject {
			t.Fatalf("%s (full): M current node visibility = %q, want project", world.Name(), facts.SupportCurrentNodeVisibility)
		}
	}

	var epState, epVis, epAuthor string
	err := pool.QueryRow(ctx, `
		select state, visibility, coalesce(made_by->>'id', '')
		from graph_nodes
		where kind = $1 and id = $2
	`, refs.BlockNodeKind, world.Endpoint()).Scan(&epState, &epVis, &epAuthor)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		facts.EndpointNodePresent = false
	case err != nil:
		t.Fatalf("verify endpoint graph_nodes row (%s, visible=%t): %v", world.Name(), visible, err)
	default:
		facts.EndpointNodePresent = true
		facts.EndpointNodeState = epState
		facts.EndpointNodeVisibility = epVis
		facts.EndpointNodeMadeBy = epAuthor
	}
	if facts.EndpointNodePresent && facts.EndpointNodeVisibility == graphstore.VisibilityAuthor {
		t.Fatalf("%s (visible=%t): endpoint E (%s) must never be author-reserved", world.Name(), visible, world.Endpoint())
	}
	if visible && (world.Shape == DeniedSupportPinShapeLostPinNoRemoval || world.Shape == DeniedSupportPinShapeLostPinNoIndexedBelow) && facts.EndpointNodePresent {
		t.Fatalf("%s (visible): endpoint E (%s) must remain absent in lost-pin visible DB, found state=%q visibility=%q",
			world.Name(), world.Endpoint(), facts.EndpointNodeState, facts.EndpointNodeVisibility)
	}

	if err := pool.QueryRow(ctx, `
		select a.ref_key, a.project_key, p.visibility,
		       exists (select 1 from artifact_retirements r where r.artifact_id = a.id),
		       coalesce((select max(v.number) from artifact_versions v where v.artifact_id = a.id), 0),
		       (select max(t.version) from document_block_texts t where t.artifact_id = a.id and t.block_id = 'b1' and t.text is null),
		       (select max(i.version) from document_indexed_versions i
		        where i.artifact_id = a.id
		          and i.version < (select max(t.version) from document_block_texts t where t.artifact_id = a.id and t.block_id = 'b1' and t.text is null)),
		       (select count(*) from document_blocks b where b.artifact_id = a.id and b.block_id = 'b1')
		from artifacts a
		join projects p on p.key = a.project_key
		where a.id = $1::uuid
	`, world.NamedDocID()).Scan(
		&facts.NamedDocRefKey, &facts.NamedDocProject, &facts.NamedDocProjectVisibility,
		&facts.NamedDocRetired, &facts.NamedDocLastVersion,
		&facts.NamedDocLatestRemovalVersion, &facts.NamedDocHighestIndexedBelowRemoval,
		&facts.NamedDocCurrentBlockRows,
	); err != nil {
		t.Fatalf("verify named document D (%s, visible=%t): %v", world.Name(), visible, err)
	}
	facts.NamedDocRemovedBlockPin = facts.NamedDocHighestIndexedBelowRemoval

	var docVis string
	err = pool.QueryRow(ctx, `select visibility from graph_nodes where kind = $1 and id = $2`,
		graphstore.KindArtifact, facts.NamedDocRefKey).Scan(&docVis)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		facts.NamedDocNodePresent = false
	case err != nil:
		t.Fatalf("verify named document D graph_nodes row (%s, visible=%t): %v", world.Name(), visible, err)
	default:
		facts.NamedDocNodePresent = true
		facts.NamedDocNodeVisibility = docVis
	}
	if facts.NamedDocNodePresent && facts.NamedDocNodeVisibility == graphstore.VisibilityAuthor {
		t.Fatalf("%s (visible=%t): named document D (%s) must never be author-reserved", world.Name(), visible, facts.NamedDocRefKey)
	}
	if facts.NamedDocRefKey != world.NamedDocRefKey() || facts.NamedDocProject != DeniedSupportPinPublicProject || facts.NamedDocProjectVisibility != "public" {
		t.Fatalf("%s (visible=%t): named doc D = (%q, %q, %q), want (%q, %q, public)",
			world.Name(), visible, facts.NamedDocRefKey, facts.NamedDocProject, facts.NamedDocProjectVisibility,
			world.NamedDocRefKey(), DeniedSupportPinPublicProject)
	}
	if facts.NamedDocLastVersion != 2 || facts.NamedDocCurrentBlockRows != 0 {
		t.Fatalf("%s (visible=%t): named doc D last_version=%d current_block_rows=%d, want 2 and 0",
			world.Name(), visible, facts.NamedDocLastVersion, facts.NamedDocCurrentBlockRows)
	}

	wantRetired := world.Shape != DeniedSupportPinShapeAddedPin
	if facts.NamedDocRetired != wantRetired {
		t.Fatalf("%s (visible=%t): named doc D retired=%t, want %t", world.Name(), visible, facts.NamedDocRetired, wantRetired)
	}
	switch world.Shape {
	case DeniedSupportPinShapeLostPinNoRemoval:
		if facts.NamedDocLatestRemovalVersion != nil || facts.NamedDocHighestIndexedBelowRemoval != nil {
			t.Fatalf("%s (visible=%t): want nil removal and nil indexed-below, got (%v, %v)",
				world.Name(), visible, intPtrString(facts.NamedDocLatestRemovalVersion), intPtrString(facts.NamedDocHighestIndexedBelowRemoval))
		}
	case DeniedSupportPinShapeLostPinNoIndexedBelow:
		if !intPtrEquals(facts.NamedDocLatestRemovalVersion, 2) || facts.NamedDocHighestIndexedBelowRemoval != nil {
			t.Fatalf("%s (visible=%t): want removal=2 and indexed-below=nil, got (%v, %v)",
				world.Name(), visible, intPtrString(facts.NamedDocLatestRemovalVersion), intPtrString(facts.NamedDocHighestIndexedBelowRemoval))
		}
	case DeniedSupportPinShapeReplacedVersion, DeniedSupportPinShapeAddedPin:
		if !intPtrEquals(facts.NamedDocLatestRemovalVersion, 2) || !intPtrEquals(facts.NamedDocHighestIndexedBelowRemoval, 1) {
			t.Fatalf("%s (visible=%t): want removal=2 and indexed-below=1, got (%v, %v)",
				world.Name(), visible, intPtrString(facts.NamedDocLatestRemovalVersion), intPtrString(facts.NamedDocHighestIndexedBelowRemoval))
		}
	}

	storedFindingKind := refs.StoredKindOf(graphstore.KindLensBlock)
	if err := pool.QueryRow(ctx, `
		select
			(select count(*)
			 from (values ($1::text, $2::text), ($3::text, $4::text), ($5::text, $6::text)) as item(kind, id)
			 join graph_nodes n on n.kind = item.kind and n.id = item.id
			 join graph_tuples t on t.from_kind = item.kind and t.from_id = item.id
			  and t.kind = $7 and t.to_kind = $8 and t.to_id = $9 and t.asserted
			 where n.state = $10 and n.visibility = $11 and n.project_key = $12),
			(select count(*)
			 from refs r
			 where r.to_kind = 'issue' and r.to_id = $13 and r.kind = 'mentions'
			   and ((r.from_kind = $1 and r.from_id = $2)
			     or (r.from_kind = $3 and r.from_id = $4)
			     or (r.from_kind = $14 and r.from_id = $6)))
	`,
		graphstore.KindRisk, world.RiskID(),
		graphstore.KindLens, world.LensID(),
		storedFindingKind, world.FindingID(),
		graphstore.TuplePartOf, refs.BlockNodeKind, world.Endpoint(),
		graphstore.StateLive, graphstore.VisibilityProject, DeniedSupportPinPublicProject,
		world.TargetIssue(), graphstore.KindLensBlock,
	).Scan(&facts.ReasoningItemsPlaced, &facts.ReasoningItemsMentioningTarget); err != nil {
		t.Fatalf("verify reasoning items (%s, visible=%t): %v", world.Name(), visible, err)
	}
	if facts.ReasoningItemsPlaced != 3 || facts.ReasoningItemsMentioningTarget != 3 {
		t.Fatalf("%s (visible=%t): reasoning items placed=%d mentioning=%d, want 3 and 3",
			world.Name(), visible, facts.ReasoningItemsPlaced, facts.ReasoningItemsMentioningTarget)
	}

	if err := pool.QueryRow(ctx, `
		select count(*) from graph_nodes n
		where n.state <> $1
		  and ((n.kind = $2 and n.id = any($3::text[]))
		    or (n.kind = $4 and n.id in (select a.ref_key from artifacts a
		                                 where a.id = any($5::uuid[])
		                                   and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id))))
	`, graphstore.StateGone, graphstore.KindIssue, []string{world.TargetIssue(), world.HomeIssue(), world.AwayIssue()},
		graphstore.KindArtifact, []string{world.SupportDocID(), world.NamedDocID()}).Scan(&facts.LiveObjectNodes); err != nil {
		t.Fatalf("verify issue and document nodes (%s, visible=%t): %v", world.Name(), visible, err)
	}
	wantObjectNodes := 3
	if !visible {
		wantObjectNodes++
	}
	if !facts.NamedDocRetired {
		wantObjectNodes++
	}
	if facts.LiveObjectNodes != wantObjectNodes {
		t.Fatalf("%s (visible=%t): %d live issue and document nodes, want %d", world.Name(), visible, facts.LiveObjectNodes, wantObjectNodes)
	}
	return facts
}

type PinTuple struct {
	Present bool   `json:"present"`
	Kind    string `json:"kind,omitempty"`
	ID      string `json:"id,omitempty"`
	Ref     string `json:"ref,omitempty"`
	Version *int   `json:"version"`
}

func (p PinTuple) Equal(other PinTuple) bool {
	if p.Present != other.Present || p.Kind != other.Kind || p.ID != other.ID || p.Ref != other.Ref {
		return false
	}
	if p.Version == nil || other.Version == nil {
		return p.Version == nil && other.Version == nil
	}
	return *p.Version == *other.Version
}

func (p PinTuple) String() string {
	if !p.Present && p.Version == nil {
		return "absent"
	}
	return fmt.Sprintf("{present=%t kind=%q id=%q ref=%q version=%s}",
		p.Present, p.Kind, p.ID, p.Ref, intPtrString(p.Version))
}

func PinTupleOfNode(parent *model.NodeParent, parentVersion *int) PinTuple {
	var versionCopy *int
	if parentVersion != nil {
		v := *parentVersion
		versionCopy = &v
	}
	if parent == nil {
		return PinTuple{Present: false, Version: versionCopy}
	}
	return PinTuple{
		Present: true,
		Kind:    parent.Kind,
		ID:      parent.ID,
		Ref:     parent.Ref,
		Version: versionCopy,
	}
}

func ExpectedReaderVisiblePinTuple(world DeniedSupportPinWorld, facts DeniedSupportPinFacts) PinTuple {
	switch world.Clause {
	case DeniedSupportPinClauseLostPin:
		return PinTuple{Present: false, Version: nil}
	case DeniedSupportPinClauseReplacedVersion, DeniedSupportPinClauseAddedPin:
		if facts.NamedDocHighestIndexedBelowRemoval == nil {
			panic("seed facts missing highest indexed version below removal for " + world.Name())
		}
		v := *facts.NamedDocHighestIndexedBelowRemoval
		return PinTuple{
			Present: true,
			Kind:    refs.BlockNodeKind,
			ID:      world.Endpoint(),
			Ref:     world.ExpectedPinnedRef(v),
			Version: &v,
		}
	default:
		panic("unexpected clause " + string(world.Clause))
	}
}

func ExpectedAuthorizedFullPinTuple(world DeniedSupportPinWorld, facts DeniedSupportPinFacts) PinTuple {
	switch world.Clause {
	case DeniedSupportPinClauseLostPin, DeniedSupportPinClauseReplacedVersion:
		v := facts.NamedDocLastVersion
		return PinTuple{
			Present: true,
			Kind:    refs.BlockNodeKind,
			ID:      world.Endpoint(),
			Ref:     world.ExpectedPinnedRef(v),
			Version: &v,
		}
	case DeniedSupportPinClauseAddedPin:
		return PinTuple{Present: false, Version: nil}
	default:
		panic("unexpected clause " + string(world.Clause))
	}
}

type DeniedSupportPinClassification struct {
	World           string                 `json:"world"`
	APIVersion      string                 `json:"api_version"`
	Kind            string                 `json:"kind"`
	EqualBaseline   bool                   `json:"equal_baseline"`
	Clause          DeniedSupportPinClause `json:"clause,omitempty"`
	BaseFull        PinTuple               `json:"base_full"`
	BaseVisible     PinTuple               `json:"base_visible"`
	PermittedTarget PinTuple               `json:"permitted_target"`
}

func ClassifyDeniedSupportPin(
	world DeniedSupportPinWorld,
	apiVersion, kind string,
	fullFacts, visibleFacts DeniedSupportPinFacts,
	baseFull, baseVisible PinTuple,
) (DeniedSupportPinClassification, error) {
	classification := DeniedSupportPinClassification{
		World:           world.Name(),
		APIVersion:      apiVersion,
		Kind:            kind,
		BaseFull:        baseFull,
		BaseVisible:     baseVisible,
		PermittedTarget: baseVisible,
	}
	wantVisible := ExpectedReaderVisiblePinTuple(world, visibleFacts)
	if !baseVisible.Equal(wantVisible) {
		return classification, fmt.Errorf("%s %s %s: baseline/visible tuple = %s, want seed-derived %s",
			world.Name(), apiVersion, kind, baseVisible, wantVisible)
	}
	if baseFull.Equal(baseVisible) {
		classification.EqualBaseline = true
		return classification, nil
	}

	fullLast := fullFacts.NamedDocLastVersion
	wantFullLast := PinTuple{
		Present: true,
		Kind:    refs.BlockNodeKind,
		ID:      world.Endpoint(),
		Ref:     world.ExpectedPinnedRef(fullLast),
		Version: &fullLast,
	}
	absent := PinTuple{Present: false, Version: nil}

	var matched DeniedSupportPinClause
	switch {
	case fullFacts.NamedDocRetired && fullFacts.NamedDocRemovedBlockPin == nil &&
		baseFull.Equal(wantFullLast) && baseVisible.Equal(absent):
		matched = DeniedSupportPinClauseLostPin
	case fullFacts.NamedDocRetired && fullFacts.NamedDocHighestIndexedBelowRemoval != nil &&
		*fullFacts.NamedDocHighestIndexedBelowRemoval != fullLast &&
		baseFull.Equal(wantFullLast) && baseVisible.Equal(wantVisible):
		matched = DeniedSupportPinClauseReplacedVersion
	case !fullFacts.NamedDocRetired && fullFacts.NamedDocHighestIndexedBelowRemoval != nil &&
		baseFull.Version == nil && baseVisible.Equal(wantVisible):
		matched = DeniedSupportPinClauseAddedPin
	default:
		return classification, fmt.Errorf("%s %s %s: unclassified baseline transition baseFull=%s -> baseVisible=%s (retired=%t last=%d removedPin=%s)",
			world.Name(), apiVersion, kind, baseFull, baseVisible, fullFacts.NamedDocRetired, fullLast, intPtrString(fullFacts.NamedDocRemovedBlockPin))
	}
	classification.Clause = matched
	if matched != world.Clause {
		return classification, fmt.Errorf("%s %s %s: classified baseline transition as %q, want %q (baseFull=%s, baseVisible=%s)",
			world.Name(), apiVersion, kind, matched, world.Clause, baseFull, baseVisible)
	}
	return classification, nil
}

type DeniedSupportPinHTTPFunc func(method, path, login string) (status int, header http.Header, body []byte)

type DeniedSupportPinArmOptions struct {
	Source       string
	Commit       string
	World        DeniedSupportPinWorld
	Visible      bool
	IsHead       bool
	RequestShape string
}

type DeniedSupportPinEdge struct {
	Raw  json.RawMessage `json:"raw"`
	Kind string          `json:"kind"`
	Node struct {
		Kind          string            `json:"kind"`
		ID            string            `json:"id"`
		Ref           string            `json:"ref"`
		Document      string            `json:"document"`
		IssueKey      *string           `json:"issue_key"`
		Parent        *model.NodeParent `json:"parent"`
		ParentVersion *int              `json:"parent_version"`
	} `json:"node"`
}

func (e DeniedSupportPinEdge) PinTuple() PinTuple {
	return PinTupleOfNode(e.Node.Parent, e.Node.ParentVersion)
}

func (e DeniedSupportPinEdge) blockItem() (kind, id, ref string, ok bool) {
	parent := e.Node.Parent
	if e.Node.Kind == refs.BlockNodeKind && e.Node.Document == "" && parent != nil &&
		(parent.Kind == "ask" || parent.Kind == "comment" || parent.Kind == "message") {
		return parent.Kind, parent.ID, parent.Ref, true
	}
	return "", "", "", false
}

func (e DeniedSupportPinEdge) sourceKey() string {
	if e.Node.Document != "" {
		return e.Node.Document
	}
	if _, _, ref, ok := e.blockItem(); ok && ref != "" {
		return ref
	}
	if e.Node.Ref != "" {
		return e.Node.Ref
	}
	return e.Node.Kind + ":" + e.Node.ID
}

type DeniedSupportPinSource struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
	Rows  int    `json:"rows"`
}

type DeniedSupportPinWholeRead struct {
	Route   string                 `json:"route"`
	Status  int                    `json:"status"`
	Headers http.Header            `json:"headers,omitempty"`
	RawBody json.RawMessage        `json:"raw_body"`
	Node    json.RawMessage        `json:"node"`
	Edges   []DeniedSupportPinEdge `json:"edges"`
}

type DeniedSupportPinPageRead struct {
	Route   string                   `json:"route"`
	Status  int                      `json:"status"`
	Headers http.Header              `json:"headers,omitempty"`
	RawBody json.RawMessage          `json:"raw_body"`
	Node    json.RawMessage          `json:"node"`
	Sources []DeniedSupportPinSource `json:"sources"`
	More    bool                     `json:"more"`
	Edges   []DeniedSupportPinEdge   `json:"edges"`
	Total   json.RawMessage          `json:"total"`
	Limit   int                      `json:"limit"`
	Offset  int                      `json:"offset"`
}

type DeniedSupportPinSurfaceReads struct {
	APIVersion   string                             `json:"api_version"`
	Surface      string                             `json:"surface"`
	CountRoute   string                             `json:"count_route"`
	CountStatus  int                                `json:"count_status"`
	CountRawBody json.RawMessage                    `json:"count_raw_body"`
	Count        int                                `json:"count"`
	PagesByLimit map[int][]DeniedSupportPinPageRead `json:"pages_by_limit"`
}

type DeniedSupportPinReaderReads struct {
	Login    string                                  `json:"login"`
	Whole    map[string]DeniedSupportPinWholeRead    `json:"whole"`
	Surfaces map[string]DeniedSupportPinSurfaceReads `json:"surfaces,omitempty"`
}

type DeniedSupportPinArm struct {
	Source       string                                 `json:"source"`
	Commit       string                                 `json:"commit"`
	World        DeniedSupportPinWorld                  `json:"world"`
	Visible      bool                                   `json:"visible"`
	IsHead       bool                                   `json:"is_head"`
	RequestShape string                                 `json:"request_shape"`
	Readers      map[string]DeniedSupportPinReaderReads `json:"readers"`
}

func ReadDeniedSupportPinArm(t testing.TB, opts DeniedSupportPinArmOptions, do DeniedSupportPinHTTPFunc) DeniedSupportPinArm {
	t.Helper()
	if opts.RequestShape == "" {
		opts.RequestShape = DeniedSupportPinRequestShape
	}
	arm := DeniedSupportPinArm{
		Source:       opts.Source,
		Commit:       opts.Commit,
		World:        opts.World,
		Visible:      opts.Visible,
		IsHead:       opts.IsHead,
		RequestShape: opts.RequestShape,
		Readers:      make(map[string]DeniedSupportPinReaderReads, 2),
	}
	targetRef := "dispatch://" + opts.World.TargetIssue()

	for _, login := range []string{DeniedSupportPinAlice, DeniedSupportPinBob} {
		readerReads := DeniedSupportPinReaderReads{
			Login: login,
			Whole: make(map[string]DeniedSupportPinWholeRead, len(deniedSupportPinAPIVersions)),
		}
		if opts.IsHead {
			readerReads.Surfaces = make(map[string]DeniedSupportPinSurfaceReads, len(deniedSupportPinAPIVersions)*len(deniedSupportPinSurfaces))
		}
		for _, apiVersion := range deniedSupportPinAPIVersions {
			route := "/api/" + apiVersion + "/references?" + url.Values{"to": {targetRef}}.Encode()
			status, header, body := do(http.MethodGet, route, login)
			if status != http.StatusOK {
				t.Fatalf("GET %s as %s (%s, visible=%t, head=%t): status=%d body=%s",
					route, login, opts.World.Name(), opts.Visible, opts.IsHead, status, string(body))
			}
			node, edges := decodeDeniedSupportPinWhole(t, apiVersion, route, body)
			readerReads.Whole[apiVersion] = DeniedSupportPinWholeRead{
				Route:   route,
				Status:  status,
				Headers: stripETag(header),
				RawBody: compactJSON(t, route, body),
				Node:    compactJSON(t, route+" node", node),
				Edges:   edges,
			}

			if !opts.IsHead {
				continue
			}

			for _, surface := range deniedSupportPinSurfaces {
				baseQuery := DeniedSupportPinReferenceRowsQuery(targetRef, surface)
				countRoute := "/api/" + apiVersion + "/reference-row-count?" + baseQuery.Encode()
				cStatus, _, cBody := do(http.MethodGet, countRoute, login)
				if cStatus != http.StatusOK {
					t.Fatalf("GET %s as %s (%s, visible=%t): status=%d body=%s",
						countRoute, login, opts.World.Name(), opts.Visible, cStatus, string(cBody))
				}
				var decodedCount struct {
					Count *int `json:"count"`
				}
				if err := json.Unmarshal(cBody, &decodedCount); err != nil || decodedCount.Count == nil {
					t.Fatalf("decode count from GET %s: err=%v body=%s", countRoute, err, string(cBody))
				}
				surfaceReads := DeniedSupportPinSurfaceReads{
					APIVersion:   apiVersion,
					Surface:      surface,
					CountRoute:   countRoute,
					CountStatus:  cStatus,
					CountRawBody: compactJSON(t, countRoute, cBody),
					Count:        *decodedCount.Count,
					PagesByLimit: make(map[int][]DeniedSupportPinPageRead, len(deniedSupportPinPageSizes)),
				}

				for _, limit := range deniedSupportPinPageSizes {
					var pages []DeniedSupportPinPageRead
					for offset := 0; ; offset += limit {
						paged := maps.Clone(baseQuery)
						paged.Set("limit", strconv.Itoa(limit))
						paged.Set("offset", strconv.Itoa(offset))
						pageRoute := "/api/" + apiVersion + "/reference-rows?" + paged.Encode()
						pStatus, pHeader, pBody := do(http.MethodGet, pageRoute, login)
						if pStatus != http.StatusOK {
							t.Fatalf("GET %s as %s (%s, visible=%t): status=%d body=%s",
								pageRoute, login, opts.World.Name(), opts.Visible, pStatus, string(pBody))
						}
						var decoded struct {
							Node    json.RawMessage          `json:"node"`
							Sources []DeniedSupportPinSource `json:"sources"`
							More    bool                     `json:"more"`
							Items   []json.RawMessage        `json:"items"`
							Total   json.RawMessage          `json:"total"`
							Limit   int                      `json:"limit"`
							Offset  int                      `json:"offset"`
						}
						if err := json.Unmarshal(pBody, &decoded); err != nil {
							t.Fatalf("decode page from GET %s: %v body=%s", pageRoute, err, string(pBody))
						}
						if decoded.Limit != limit || decoded.Offset != offset || string(bytes.TrimSpace(decoded.Total)) != "null" {
							t.Fatalf("GET %s answered limit=%d offset=%d total=%s, want %d, %d, null",
								pageRoute, decoded.Limit, decoded.Offset, string(decoded.Total), limit, offset)
						}
						page := DeniedSupportPinPageRead{
							Route:   pageRoute,
							Status:  pStatus,
							Headers: stripETag(pHeader),
							RawBody: compactJSON(t, pageRoute, pBody),
							Node:    compactJSON(t, pageRoute+" node", decoded.Node),
							Sources: decoded.Sources,
							More:    decoded.More,
							Edges:   decodeDeniedSupportPinEdges(t, pageRoute, decoded.Items),
							Total:   decoded.Total,
							Limit:   decoded.Limit,
							Offset:  decoded.Offset,
						}
						pages = append(pages, page)
						if !page.More {
							break
						}
						if len(page.Edges) != limit {
							t.Fatalf("GET %s returned %d items for limit=%d with more=true", pageRoute, len(page.Edges), limit)
						}
						if offset > 1000 {
							t.Fatalf("GET %s pagination exceeded 1000 rows", pageRoute)
						}
					}
					surfaceReads.PagesByLimit[limit] = pages
				}
				readerReads.Surfaces[apiVersion+"/"+surface] = surfaceReads
			}
		}
		arm.Readers[login] = readerReads
	}
	return arm
}

type DeniedSupportPinKindVerdict struct {
	APIVersion         string   `json:"api_version"`
	Kind               string   `json:"kind"`
	BaseFullTuple      PinTuple `json:"base_full_tuple"`
	BaseVisibleTuple   PinTuple `json:"base_visible_tuple"`
	HeadFullTuple      PinTuple `json:"head_full_tuple"`
	HeadVisibleTuple   PinTuple `json:"head_visible_tuple"`
	AliceBaseFullTuple PinTuple `json:"alice_base_full_tuple"`
	AliceHeadFullTuple PinTuple `json:"alice_head_full_tuple"`
	Passed             bool     `json:"passed"`
}

type DeniedSupportPinFourArmReport struct {
	World                DeniedSupportPinWorld                                `json:"world"`
	RequestShape         string                                               `json:"request_shape"`
	BaselineCommit       string                                               `json:"baseline_commit"`
	HeadCommit           string                                               `json:"head_commit"`
	BaselineBinarySHA256 string                                               `json:"baseline_binary_sha256,omitempty"`
	HeadBinarySHA256     string                                               `json:"head_binary_sha256,omitempty"`
	FullFacts            DeniedSupportPinFacts                                `json:"full_facts"`
	VisibleFacts         DeniedSupportPinFacts                                `json:"visible_facts"`
	Classifications      map[string]map[string]DeniedSupportPinClassification `json:"classifications"`
	Verdicts             map[string]map[string]DeniedSupportPinKindVerdict    `json:"verdicts"`
}

func VerifyDeniedSupportPinFourArms(
	t *testing.T,
	world DeniedSupportPinWorld,
	fullFacts, visibleFacts DeniedSupportPinFacts,
	baseFull, baseVisible, headFull, headVisible DeniedSupportPinArm,
) DeniedSupportPinFourArmReport {
	t.Helper()
	report := DeniedSupportPinFourArmReport{
		World:           world,
		RequestShape:    headFull.RequestShape,
		BaselineCommit:  baseFull.Commit,
		HeadCommit:      headFull.Commit,
		FullFacts:       fullFacts,
		VisibleFacts:    visibleFacts,
		Classifications: make(map[string]map[string]DeniedSupportPinClassification, len(deniedSupportPinAPIVersions)),
		Verdicts:        make(map[string]map[string]DeniedSupportPinKindVerdict, len(deniedSupportPinAPIVersions)),
	}
	for _, apiVersion := range deniedSupportPinAPIVersions {
		report.Classifications[apiVersion] = make(map[string]DeniedSupportPinClassification, len(DeniedSupportPinKinds))
		report.Verdicts[apiVersion] = make(map[string]DeniedSupportPinKindVerdict, len(DeniedSupportPinKinds))
	}

	for _, kind := range DeniedSupportPinKinds {
		t.Run(kind, func(t *testing.T) {
			for _, apiVersion := range deniedSupportPinAPIVersions {
				t.Run(apiVersion, func(t *testing.T) {
					verdict := DeniedSupportPinKindVerdict{
						APIVersion: apiVersion,
						Kind:       kind,
					}
					defer func() {
						verdict.Passed = !t.Failed()
						report.Verdicts[apiVersion][kind] = verdict
					}()

					bobBF := mustFindEdge(t, "base/full bob "+apiVersion, baseFull.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)
					bobBV := mustFindEdge(t, "base/visible bob "+apiVersion, baseVisible.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)
					bobHF := mustFindEdge(t, "head/full bob "+apiVersion, headFull.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)
					bobHV := mustFindEdge(t, "head/visible bob "+apiVersion, headVisible.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)

					aliceBF := mustFindEdge(t, "base/full alice "+apiVersion, baseFull.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)
					aliceBV := mustFindEdge(t, "base/visible alice "+apiVersion, baseVisible.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)
					aliceHF := mustFindEdge(t, "head/full alice "+apiVersion, headFull.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)
					aliceHV := mustFindEdge(t, "head/visible alice "+apiVersion, headVisible.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)

					verdict.BaseFullTuple = bobBF.PinTuple()
					verdict.BaseVisibleTuple = bobBV.PinTuple()
					verdict.HeadFullTuple = bobHF.PinTuple()
					verdict.HeadVisibleTuple = bobHV.PinTuple()
					verdict.AliceBaseFullTuple = aliceBF.PinTuple()
					verdict.AliceHeadFullTuple = aliceHF.PinTuple()

					classification, err := ClassifyDeniedSupportPin(
						world, apiVersion, kind, fullFacts, visibleFacts,
						bobBF.PinTuple(), bobBV.PinTuple(),
					)
					report.Classifications[apiVersion][kind] = classification
					if err != nil {
						t.Errorf("baseline classification failed: %v", err)
					}
					requireOnlyPinTupleDiffersOnEdge(t, "baseline full vs visible bob "+apiVersion+" "+kind, bobBF.Raw, bobBV.Raw)

					if !bobHF.PinTuple().Equal(classification.PermittedTarget) {
						t.Errorf("bob %s %s head/full pin tuple = %s, want permitted baseline/visible tuple %s",
							apiVersion, kind, bobHF.PinTuple(), classification.PermittedTarget)
					}
					if !bobHV.PinTuple().Equal(classification.PermittedTarget) {
						t.Errorf("bob %s %s head/visible pin tuple = %s, want baseline/visible tuple %s",
							apiVersion, kind, bobHV.PinTuple(), classification.PermittedTarget)
					}
					if classification.EqualBaseline {
						requireEqualRawJSON(t, "bob "+apiVersion+" "+kind+" head/full vs equal base/full whole", bobHF.Raw, bobBF.Raw)
					}
					requireEqualRawJSON(t, "bob "+apiVersion+" "+kind+" head/full vs head/visible whole", bobHF.Raw, bobHV.Raw)
					requireEqualRawJSON(t, "bob "+apiVersion+" "+kind+" head/full vs base/visible whole", bobHF.Raw, bobBV.Raw)
					requireEqualRawJSON(t, "bob "+apiVersion+" "+kind+" head/visible vs base/visible whole", bobHV.Raw, bobBV.Raw)

					requireEqualRawJSON(t, "alice "+apiVersion+" "+kind+" head/full vs base/full whole", aliceHF.Raw, aliceBF.Raw)
					requireEqualRawJSON(t, "alice "+apiVersion+" "+kind+" head/visible vs base/visible whole", aliceHV.Raw, aliceBV.Raw)

					verifyKindPages(t, world, apiVersion, kind, DeniedSupportPinBob, bobHF, bobHV, headFull, headVisible)
					verifyKindPages(t, world, apiVersion, kind, DeniedSupportPinAlice, aliceHF, aliceHV, headFull, headVisible)
				})
			}
		})
	}

	t.Run("complete_response", func(t *testing.T) {
		for _, apiVersion := range deniedSupportPinAPIVersions {
			bobBFWhole := baseFull.Readers[DeniedSupportPinBob].Whole[apiVersion]
			bobBVWhole := baseVisible.Readers[DeniedSupportPinBob].Whole[apiVersion]
			bobHFWhole := headFull.Readers[DeniedSupportPinBob].Whole[apiVersion]
			bobHVWhole := headVisible.Readers[DeniedSupportPinBob].Whole[apiVersion]

			requireOnlyPinTuplesDifferOnWholeResponse(t, "baseline full vs visible bob "+apiVersion, world, apiVersion, bobBFWhole.RawBody, bobBVWhole.RawBody)
			requireEqualRawJSON(t, "bob "+apiVersion+" whole head/full vs head/visible", bobHFWhole.RawBody, bobHVWhole.RawBody)
			requireEqualRawJSON(t, "bob "+apiVersion+" whole head/full vs base/visible", bobHFWhole.RawBody, bobBVWhole.RawBody)
			requireEqualRawJSON(t, "bob "+apiVersion+" whole head/visible vs base/visible", bobHVWhole.RawBody, bobBVWhole.RawBody)
			aliceBFWhole := baseFull.Readers[DeniedSupportPinAlice].Whole[apiVersion]
			aliceBVWhole := baseVisible.Readers[DeniedSupportPinAlice].Whole[apiVersion]
			aliceHFWhole := headFull.Readers[DeniedSupportPinAlice].Whole[apiVersion]
			aliceHVWhole := headVisible.Readers[DeniedSupportPinAlice].Whole[apiVersion]

			requireEqualRawJSON(t, "alice "+apiVersion+" whole head/full vs base/full", aliceHFWhole.RawBody, aliceBFWhole.RawBody)
			requireEqualRawJSON(t, "alice "+apiVersion+" whole head/visible vs base/visible", aliceHVWhole.RawBody, aliceBVWhole.RawBody)

			verifyCompleteSurfaces(t, world, apiVersion, DeniedSupportPinBob, headFull, headVisible, true)
			verifyCompleteSurfaces(t, world, apiVersion, DeniedSupportPinAlice, headFull, headVisible, false)
		}
	})

	return report
}

func VerifyDeniedSupportPinHeadArms(
	t *testing.T,
	world DeniedSupportPinWorld,
	fullFacts, visibleFacts DeniedSupportPinFacts,
	headFull, headVisible DeniedSupportPinArm,
) {
	t.Helper()
	wantBob := ExpectedReaderVisiblePinTuple(world, visibleFacts)
	wantAliceFull := ExpectedAuthorizedFullPinTuple(world, fullFacts)

	for _, kind := range DeniedSupportPinKinds {
		t.Run(kind, func(t *testing.T) {
			for _, apiVersion := range deniedSupportPinAPIVersions {
				bobHF := mustFindEdge(t, "head/full bob "+apiVersion, headFull.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)
				bobHV := mustFindEdge(t, "head/visible bob "+apiVersion, headVisible.Readers[DeniedSupportPinBob].Whole[apiVersion].Edges, world, kind)
				aliceHF := mustFindEdge(t, "head/full alice "+apiVersion, headFull.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)
				aliceHV := mustFindEdge(t, "head/visible alice "+apiVersion, headVisible.Readers[DeniedSupportPinAlice].Whole[apiVersion].Edges, world, kind)

				if !bobHF.PinTuple().Equal(wantBob) {
					t.Errorf("bob %s %s head/full pin tuple = %s, want %s", apiVersion, kind, bobHF.PinTuple(), wantBob)
				}
				if !bobHV.PinTuple().Equal(wantBob) {
					t.Errorf("bob %s %s head/visible pin tuple = %s, want %s", apiVersion, kind, bobHV.PinTuple(), wantBob)
				}
				requireEqualRawJSON(t, "bob "+apiVersion+" "+kind+" head/full vs head/visible whole", bobHF.Raw, bobHV.Raw)

				if world.Clause == DeniedSupportPinClauseAddedPin {
					if aliceHF.PinTuple().Version != nil {
						t.Errorf("alice %s %s head/full pin tuple = %s, want unversioned (version == nil)", apiVersion, kind, aliceHF.PinTuple())
					}
				} else if !aliceHF.PinTuple().Equal(wantAliceFull) {
					t.Errorf("alice %s %s head/full pin tuple = %s, want %s", apiVersion, kind, aliceHF.PinTuple(), wantAliceFull)
				}
				if !aliceHV.PinTuple().Equal(wantBob) {
					t.Errorf("alice %s %s head/visible pin tuple = %s, want %s", apiVersion, kind, aliceHV.PinTuple(), wantBob)
				}

				verifyKindPages(t, world, apiVersion, kind, DeniedSupportPinBob, bobHF, bobHV, headFull, headVisible)
				verifyKindPages(t, world, apiVersion, kind, DeniedSupportPinAlice, aliceHF, aliceHV, headFull, headVisible)
			}
		})
	}

	t.Run("complete_response", func(t *testing.T) {
		for _, apiVersion := range deniedSupportPinAPIVersions {
			bobHFWhole := headFull.Readers[DeniedSupportPinBob].Whole[apiVersion]
			bobHVWhole := headVisible.Readers[DeniedSupportPinBob].Whole[apiVersion]
			requireEqualRawJSON(t, "bob "+apiVersion+" whole head/full vs head/visible", bobHFWhole.RawBody, bobHVWhole.RawBody)

			verifyCompleteSurfaces(t, world, apiVersion, DeniedSupportPinBob, headFull, headVisible, true)
			verifyCompleteSurfaces(t, world, apiVersion, DeniedSupportPinAlice, headFull, headVisible, false)
		}
	})
}

func verifyKindPages(
	t *testing.T,
	world DeniedSupportPinWorld,
	apiVersion, kind, login string,
	wholeFullEdge, wholeVisibleEdge DeniedSupportPinEdge,
	headFull, headVisible DeniedSupportPinArm,
) {
	t.Helper()
	for _, surface := range deniedSupportPinSurfaces {
		key := apiVersion + "/" + surface
		fullSurf := headFull.Readers[login].Surfaces[key]
		visSurf := headVisible.Readers[login].Surfaces[key]
		for _, limit := range deniedSupportPinPageSizes {
			fullJoined := joinPageEdges(fullSurf.PagesByLimit[limit])
			visJoined := joinPageEdges(visSurf.PagesByLimit[limit])
			pageFullEdge := mustFindEdge(t, fmt.Sprintf("head/full %s %s/%s limit=%d", login, apiVersion, surface, limit), fullJoined, world, kind)
			pageVisEdge := mustFindEdge(t, fmt.Sprintf("head/visible %s %s/%s limit=%d", login, apiVersion, surface, limit), visJoined, world, kind)

			requireEqualRawJSON(t, fmt.Sprintf("%s %s/%s limit=%d %s head/full page vs whole", login, apiVersion, surface, limit, kind),
				pageFullEdge.Raw, wholeFullEdge.Raw)
			requireEqualRawJSON(t, fmt.Sprintf("%s %s/%s limit=%d %s head/visible page vs whole", login, apiVersion, surface, limit, kind),
				pageVisEdge.Raw, wholeVisibleEdge.Raw)
			if login == DeniedSupportPinBob {
				requireEqualRawJSON(t, fmt.Sprintf("bob %s/%s limit=%d %s head/full vs head/visible page", apiVersion, surface, limit, kind),
					pageFullEdge.Raw, pageVisEdge.Raw)
			}
		}
	}
}

func verifyCompleteSurfaces(
	t *testing.T,
	world DeniedSupportPinWorld,
	apiVersion, login string,
	headFull, headVisible DeniedSupportPinArm,
	requireFullVisibleEqual bool,
) {
	t.Helper()
	for _, surface := range deniedSupportPinSurfaces {
		key := apiVersion + "/" + surface
		fullWhole := headFull.Readers[login].Whole[apiVersion]
		visWhole := headVisible.Readers[login].Whole[apiVersion]
		fullSurf := headFull.Readers[login].Surfaces[key]
		visSurf := headVisible.Readers[login].Surfaces[key]

		if requireFullVisibleEqual {
			requireEqualRawJSON(t, fmt.Sprintf("%s %s/%s count head/full vs head/visible", login, apiVersion, surface),
				fullSurf.CountRawBody, visSurf.CountRawBody)
		}

		for _, limit := range deniedSupportPinPageSizes {
			verifySameHeadPagesAndCount(t, fmt.Sprintf("%s head/full %s/%s limit=%d", login, apiVersion, surface, limit),
				world, surface, limit, fullWhole, fullSurf.PagesByLimit[limit], fullSurf.Count)
			verifySameHeadPagesAndCount(t, fmt.Sprintf("%s head/visible %s/%s limit=%d", login, apiVersion, surface, limit),
				world, surface, limit, visWhole, visSurf.PagesByLimit[limit], visSurf.Count)

			if requireFullVisibleEqual {
				fullPages := fullSurf.PagesByLimit[limit]
				visPages := visSurf.PagesByLimit[limit]
				if len(fullPages) != len(visPages) {
					t.Errorf("%s %s/%s limit=%d: head/full took %d pages, head/visible took %d pages",
						login, apiVersion, surface, limit, len(fullPages), len(visPages))
					continue
				}
				for idx := range fullPages {
					requireEqualRawJSON(t, fmt.Sprintf("%s %s/%s limit=%d page %d head/full vs head/visible",
						login, apiVersion, surface, limit, idx), fullPages[idx].RawBody, visPages[idx].RawBody)
				}
			}
		}
	}
}

func verifySameHeadPagesAndCount(
	t *testing.T,
	label string,
	world DeniedSupportPinWorld,
	surface string,
	limit int,
	whole DeniedSupportPinWholeRead,
	pages []DeniedSupportPinPageRead,
	count int,
) {
	t.Helper()
	wantEdges, wantSources := surfaceOracle(whole.Edges, world.TargetIssue(), surface)
	if len(wantEdges) != len(DeniedSupportPinKinds) {
		t.Errorf("%s: whole oracle holds %d edges, want %d", label, len(wantEdges), len(DeniedSupportPinKinds))
	}
	if count != len(wantEdges) {
		t.Errorf("%s: count = %d, want %d", label, count, len(wantEdges))
	}

	var joined []DeniedSupportPinEdge
	for idx, page := range pages {
		requireEqualRawJSON(t, fmt.Sprintf("%s page %d node vs whole", label, idx), page.Node, whole.Node)
		var expectedSources []DeniedSupportPinSource
		for at := range page.Edges {
			place := len(joined) + at
			if place < len(wantSources) && !slices.Contains(expectedSources, wantSources[place]) {
				expectedSources = append(expectedSources, wantSources[place])
			}
		}
		if !slices.Equal(page.Sources, expectedSources) {
			t.Errorf("%s page %d sources = %+v, want %+v", label, idx, page.Sources, expectedSources)
		}
		joined = append(joined, page.Edges...)
	}

	if len(joined) != len(wantEdges) {
		t.Errorf("%s: joined pages hold %d rows, whole holds %d", label, len(joined), len(wantEdges))
		return
	}
	for idx := range joined {
		requireEqualRawJSON(t, fmt.Sprintf("%s row %d page vs whole", label, idx), joined[idx].Raw, wantEdges[idx].Raw)
	}
	if len(wantEdges) > 0 {
		wantPageCount := (len(wantEdges) + limit - 1) / limit
		if len(pages) != wantPageCount {
			t.Errorf("%s: %d rows at limit %d took %d pages, want %d", label, len(wantEdges), limit, len(pages), wantPageCount)
		}
	}
}

func surfaceOracle(whole []DeniedSupportPinEdge, issue, surface string) ([]DeniedSupportPinEdge, []DeniedSupportPinSource) {
	edgeKinds := DeniedSupportPinEdgeKinds()
	var order []string
	groups := map[string][]DeniedSupportPinEdge{}
	nodes := map[string]map[string]bool{}
	for _, edge := range whole {
		if !slices.Contains(edgeKinds, edge.Kind) || !slices.Contains(deniedSupportPinNodeKinds, edge.Node.Kind) {
			continue
		}
		if surface == "details" {
			item := edge.Node.Kind
			if kind, _, _, ok := edge.blockItem(); ok {
				item = kind
			}
			if (item == "ask" || item == "comment" || item == "message") && edge.Node.IssueKey != nil && *edge.Node.IssueKey == issue {
				continue
			}
		}
		key := edge.sourceKey()
		if _, seen := groups[key]; !seen {
			order = append(order, key)
			nodes[key] = map[string]bool{}
		}
		groups[key] = append(groups[key], edge)
		nodes[key][edge.Node.Kind+":"+edge.Node.ID] = true
	}
	var edges []DeniedSupportPinEdge
	var sources []DeniedSupportPinSource
	for _, key := range order {
		for _, edge := range groups[key] {
			edges = append(edges, edge)
			sources = append(sources, DeniedSupportPinSource{
				Key:   key,
				Nodes: len(nodes[key]),
				Rows:  len(groups[key]),
			})
		}
	}
	return edges, sources
}

func decodeDeniedSupportPinWhole(t testing.TB, apiVersion, route string, body []byte) (json.RawMessage, []DeniedSupportPinEdge) {
	t.Helper()
	if apiVersion == "v1" {
		var whole struct {
			Node  json.RawMessage   `json:"node"`
			Edges []json.RawMessage `json:"edges"`
		}
		if err := json.Unmarshal(body, &whole); err != nil {
			t.Fatalf("decode v1 whole %s: %v body=%s", route, err, string(body))
		}
		return whole.Node, decodeDeniedSupportPinEdges(t, route, whole.Edges)
	}
	var whole struct {
		Node  json.RawMessage   `json:"node"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &whole); err != nil {
		t.Fatalf("decode v2 whole %s: %v body=%s", route, err, string(body))
	}
	return whole.Node, decodeDeniedSupportPinEdges(t, route, whole.Items)
}

func decodeDeniedSupportPinEdges(t testing.TB, route string, raws []json.RawMessage) []DeniedSupportPinEdge {
	t.Helper()
	edges := make([]DeniedSupportPinEdge, len(raws))
	for idx, raw := range raws {
		if err := json.Unmarshal(raw, &edges[idx]); err != nil {
			t.Fatalf("decode edge %d of %s: %v raw=%s", idx, route, err, string(raw))
		}
		edges[idx].Raw = compactJSON(t, fmt.Sprintf("%s edge %d", route, idx), raw)
	}
	return edges
}

func joinPageEdges(pages []DeniedSupportPinPageRead) []DeniedSupportPinEdge {
	var joined []DeniedSupportPinEdge
	for _, page := range pages {
		joined = append(joined, page.Edges...)
	}
	return joined
}

func mustFindEdge(t *testing.T, where string, edges []DeniedSupportPinEdge, world DeniedSupportPinWorld, kind string) DeniedSupportPinEdge {
	t.Helper()
	wantID := world.ItemID(kind)
	var found *DeniedSupportPinEdge
	for idx := range edges {
		if edges[idx].Node.Kind == kind && edges[idx].Node.ID == wantID {
			if found != nil {
				t.Fatalf("%s: duplicate edge for %s/%s", where, kind, wantID)
			}
			found = &edges[idx]
		}
	}
	if found == nil {
		t.Fatalf("%s: missing edge for %s/%s (got %d edges)", where, kind, wantID, len(edges))
	}
	return *found
}

func requireOnlyPinTupleDiffersOnEdge(t *testing.T, label string, left, right json.RawMessage) {
	t.Helper()
	strippedLeft := stripPinFromEdgeJSON(t, label+" left", left)
	strippedRight := stripPinFromEdgeJSON(t, label+" right", right)
	requireEqualRawJSON(t, label+" (non-pin fields)", strippedLeft, strippedRight)
}

func requireOnlyPinTuplesDifferOnWholeResponse(t *testing.T, label string, world DeniedSupportPinWorld, apiVersion string, left, right json.RawMessage) {
	t.Helper()
	listKey := "edges"
	if apiVersion == "v2" {
		listKey = "items"
	}
	strippedLeft := stripPinsFromWholeJSON(t, label+" left", world, listKey, left)
	strippedRight := stripPinsFromWholeJSON(t, label+" right", world, listKey, right)
	requireEqualRawJSON(t, label+" (non-pin fields)", strippedLeft, strippedRight)
}

func decodeJSONMap(t *testing.T, label string, raw json.RawMessage) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("decode %s: %v", label, err)
	}
	return obj
}

func stripPinFromEdgeJSON(t *testing.T, label string, raw json.RawMessage) json.RawMessage {
	t.Helper()
	obj := decodeJSONMap(t, label, raw)
	if node, ok := obj["node"].(map[string]any); ok {
		delete(node, "parent")
		delete(node, "parent_version")
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("encode %s: %v", label, err)
	}
	return encoded
}

func stripPinsFromWholeJSON(t *testing.T, label string, world DeniedSupportPinWorld, listKey string, raw json.RawMessage) json.RawMessage {
	t.Helper()
	obj := decodeJSONMap(t, label, raw)
	if rows, ok := obj[listKey].([]any); ok {
		for _, item := range rows {
			edge, ok := item.(map[string]any)
			if !ok {
				continue
			}
			node, ok := edge["node"].(map[string]any)
			if !ok {
				continue
			}
			kind, _ := node["kind"].(string)
			id, _ := node["id"].(string)
			if slices.Contains(DeniedSupportPinKinds, kind) && id == world.ItemID(kind) {
				delete(node, "parent")
				delete(node, "parent_version")
			}
		}
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("encode %s: %v", label, err)
	}
	return encoded
}

func requireEqualRawJSON(t *testing.T, label string, got, want json.RawMessage) {
	t.Helper()
	if !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
		t.Errorf("%s mismatch:\ngot:  %s\nwant: %s", label, string(got), string(want))
	}
}

func compactJSON(t testing.TB, label string, raw []byte) json.RawMessage {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		t.Fatalf("compact JSON for %s: %v (raw=%s)", label, err, string(raw))
	}
	return out.Bytes()
}

func stripETag(header http.Header) http.Header {
	if header == nil {
		return nil
	}
	copied := header.Clone()
	copied.Del("ETag")
	return copied
}

func intPtrEquals(p *int, want int) bool {
	return p != nil && *p == want
}

func intPtrString(p *int) string {
	if p == nil {
		return "nil"
	}
	return strconv.Itoa(*p)
}
