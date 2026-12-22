//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func init() {
	actorRowRegister([]actorRowSpec{
		{
			id:      "r01-post-api-v1-issues-key-claim-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/claim",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueClaim("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-claim-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/claim",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueClaim("/api/v2") },
		},
		{
			id:      "r01-delete-api-v1-issues-key-claim-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/issues/{key}/claim",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueClaimRelease("/api/v1") },
		},
		{
			id:      "r01-delete-api-v2-issues-key-claim-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/issues/{key}/claim",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueClaimRelease("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-issues-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueCreate("/api/v1/issues") },
		},
		{
			id:      "r01-post-api-v2-issues-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueCreate("/api/v2/issues") },
		},
		{
			id:      "r01-patch-api-v1-issues-key-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/issues/{key}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssuePatchPlain("/api/v1") },
		},
		{
			id:      "r01-patch-api-v2-issues-key-actor-id-plain",
			method:  http.MethodPatch,
			pattern: "/api/v2/issues/{key}",
			field:   "actor.id",
			branch:  "plain",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssuePatchPlain("/api/v2") },
		},
		{
			id:      "r01-patch-api-v2-issues-key-actor-id-status-change",
			method:  http.MethodPatch,
			pattern: "/api/v2/issues/{key}",
			field:   "actor.id",
			branch:  "status-change",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssuePatchStatusChangeV2() },
		},
		{
			id:      "r01-post-api-v1-issues-key-status-writes-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/status-writes",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStatusWrite("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-issues-key-status-writes-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/status-writes",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStatusWrite("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-issues-key-status-change-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/status-change",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStatusChangeV1() },
		},
		{
			id:      "r01-put-api-v1-issues-key-design-gates-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/design-gates",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueDesignGatesV1() },
		},
		{
			id:      "r01-put-api-v1-issues-key-role-holders-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/role-holders",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildRoleHolders("/api/v1", "/role-holders") },
		},
		{
			id:      "r01-put-api-v2-issues-key-role-holder-set-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/role-holder-set",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildRoleHolders("/api/v2", "/role-holder-set") },
		},
		{
			id:      "r01-put-api-v2-issues-key-role-holder-session-set-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/role-holder-session-set",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildRoleHolders("/api/v2", "/role-holder-session-set")
			},
		},
		{
			id:      "r01-post-api-v1-issues-key-handoffs-phase-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/handoffs/{phase}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildHandoffV1() },
		},
		{
			id:      "r01-post-api-v2-issues-key-handoffs-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/handoffs",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildHandoffV2() },
		},
		{
			id:      "r01-post-api-v1-issues-key-nodes-id-state-actor-id-no-person-credential",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/nodes/{id}/state",
			field:   "actor.id",
			branch:  "no-person-credential",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildNodeState() },
		},
		{
			id:      "r01-post-api-v1-issues-key-nodes-id-settle-actor-id-no-person-credential",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/nodes/{id}/settle",
			field:   "actor.id",
			branch:  "no-person-credential",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildNodeSettle() },
		},
		{
			id:      "r01-put-api-v1-issues-key-plans-id-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/plans/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssuePlan("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-plans-id-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/plans/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssuePlan("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-issues-key-steps-id-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/steps/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStep("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-steps-id-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/steps/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStep("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-issues-key-steps-id-rating-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/steps/{id}/rating",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepRating("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-steps-id-rating-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/steps/{id}/rating",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepRating("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-issues-key-steps-id-experiment-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/steps/{id}/experiment",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepExperiment("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-steps-id-experiment-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/steps/{id}/experiment",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepExperiment("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-issues-key-steps-id-commit-set-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/steps/{id}/commit-set",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepCommitSet("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-steps-id-commit-set-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/steps/{id}/commit-set",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueStepCommitSet("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-issues-key-attestations-generation-task-attester-place-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueAttestation("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-issues-key-attestations-generation-task-attester-place-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueAttestation("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-issues-key-lenses-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/lenses",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildLensInvoke("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-issues-key-lenses-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/lenses",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildLensInvoke("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-issues-key-nodes-id-findings-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/nodes/{id}/findings",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildLensFinding() },
		},
		{
			id:      "r01-post-api-v1-issues-key-risks-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/risks",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildRiskWrite() },
		},
		{
			id:      "r01-post-api-v1-issues-key-constraints-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/constraints",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildConstraintWrite() },
		},
		{
			id:      "r01-post-api-v1-issues-key-nodes-id-pointers-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/nodes/{id}/pointers",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPointerWrite() },
		},
		{
			id:      "r01-post-api-v1-issues-key-artifacts-slug-premortem-convert-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPremortemConvert() },
		},
		{
			id:      "r01-post-api-v1-issues-key-results-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/results",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCheckResult("/api/v1", false) },
		},
		{
			id:      "r01-post-api-v2-issues-key-results-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/results",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCheckResult("/api/v2", false) },
		},
		{
			id:      "r01-post-api-v1-issues-key-results-dry-run-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/results/dry-run",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCheckResult("/api/v1", true) },
		},
		{
			id:      "r01-post-api-v2-issues-key-results-dry-run-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/results/dry-run",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCheckResult("/api/v2", true) },
		},
		{
			id:      "r01-post-api-v1-results-id-retract-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/results/{id}/retract",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildResultRetractV1() },
		},
		{
			id:      "r01-put-api-v2-results-id-state-actor-id-state-retracted",
			method:  http.MethodPut,
			pattern: "/api/v2/results/{id}/state",
			field:   "actor.id",
			branch:  "state:retracted",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildResultRetractV2() },
		},
	})
}

func (c *actorRowCase) buildIssueClaim(prefix string) identifierBuiltRequest {
	issue := c.seedIssueTodo()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/claim",
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssueClaimRelease(prefix string) identifierBuiltRequest {
	issue := c.seedIssueTodo()
	c.seedCall(http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{
		"actor": actorRowSession(c.seedActorID()),
	}, credSharedAgent, http.StatusOK)
	if c.needsOwnershipRewrite() {
		c.seedSQL(`UPDATE issues SET claimed_by = jsonb_set(claimed_by, '{actor}', $1::jsonb) WHERE key = $2`,
			actorRowMarshal(c.t, c.actorMap()), issue.Key)
	}
	// issue.released carries the claim it clears, its time included, as previous_claim.
	c.recordSeedTime("issues.claimed_at", c.seedRowTime(`SELECT claimed_at FROM issues WHERE key = $1`, issue.Key))
	// The claim's actor is claimed_by itself (outbox/write_recipients.go:21 at 222d669e reads its
	// kind and id), so the rewrite's nested actor key leaves it naming the seed's session, which
	// the release's previous_claim carries (api/issue_claim.go:861, claimEvent :470-484).
	seeds := c.recipientSeeds(true, "issue.released")
	seeds.PreviousClaimant = c.seedActorID()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/claim",
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowIssueSources,
		seeds:   seeds,
	})
}

func (c *actorRowCase) buildIssueCreate(path string) identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path: path,
		body: map[string]any{
			"project": proj,
			"title":   "Row 1 created issue",
			"actor":   c.actorMap(),
		},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssuePatchPlain(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	c.recordIssueSearchSeeds(issue)
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key,
		body:    map[string]any{"title": "Patched issue title", "actor": c.actorMap()},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssuePatchStatusChangeV2() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: "/api/v2/issues/" + issue.Key,
		body: map[string]any{
			"status":           "todo",
			"include_children": true,
			"actor":            c.actorMap(),
		},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssueStatusWrite(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	var lastSeq int64
	if err := c.stack.Pool.QueryRow(context.Background(), `SELECT last_seq FROM issues WHERE key = $1`, issue.Key).Scan(&lastSeq); err != nil {
		c.t.Fatalf("read last_seq of %s: %v", issue.Key, err)
	}
	writeID := fmt.Sprintf("0195d1a0-3242-7000-9000-%012x", c.env.Seq)
	return c.built(actorRowReq{
		path: prefix + "/issues/" + issue.Key + "/status-writes",
		body: map[string]any{
			"status":            "todo",
			"expected_sequence": lastSeq,
			"write_id":          writeID,
			"actor":             c.actorMap(),
		},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssueStatusChangeV1() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/status-change",
		body:    map[string]any{"status": "todo", "actor": c.actorMap()},
		sources: actorRowIssueSources,
	})
}

func (c *actorRowCase) buildIssueDesignGatesV1() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: "/api/v1/issues/" + issue.Key + "/design-gates",
		body: map[string]any{
			"gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID}},
			"actor": c.actorMap(),
		},
		sources: actorRowDesignGateSources,
		stored:  c.storedCount(`SELECT count(*) FROM design_gates WHERE issue = $1 AND step = 'spec'`, issue.Key),
	})
}

// daemonActor returns the issue's Legion daemon session for the ordinary form (which admits
// the write on the shared token), and this form's actor id otherwise (every other spelling
// takes the compat 403 refusal after the warning).
func (c *actorRowCase) daemonActor(issueKey string) map[string]string {
	if c.form == "ordinary" {
		proj, _, _ := strings.Cut(issueKey, "-")
		return actorRowSession("legion-daemon:" + proj)
	}
	return c.actorMap()
}

func (c *actorRowCase) buildRoleHolders(prefix, suffix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: prefix + "/issues/" + issue.Key + suffix,
		body: map[string]any{
			"holders": []map[string]any{{"role": "implementer", "session": actorRowSeedSession}},
			"actor":   c.daemonActor(issue.Key),
		},
		sources: actorRowRoleHolderSources,
	})
}

func (c *actorRowCase) buildHandoffV1() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/handoffs/plan",
		body:    map[string]any{"body": `{"ok":true}`, "actor": c.actorMap()},
		sources: actorRowHandoffSources,
	})
}

func (c *actorRowCase) buildHandoffV2() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    "/api/v2/issues/" + issue.Key + "/handoffs",
		body:    map[string]any{"phase": "plan", "body": `{"ok":true}`, "actor": c.actorMap()},
		sources: actorRowHandoffSources,
	})
}

func (c *actorRowCase) buildNodeState() identifierBuiltRequest {
	issue := c.seedIssue()
	lens := c.seedLens(issue.Key, "trade-off")
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/nodes/" + url.PathEscape("lens/"+lens.ID) + "/state",
		body:    map[string]any{"state": "overtaken", "actor": c.actorMap()},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_tuples WHERE who->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildNodeSettle() identifierBuiltRequest {
	issue := c.seedIssue()
	// Settle requires a credential holding person or proving the proposal's author (maySettle); a
	// personal token with no scopes proves no person scope (reaching requireActor) while still
	// proving its owner as the lens's author.
	tok := c.mintNoScopeToken()
	lens := c.seedLensAs(issue.Key, "trade-off", tok)
	c.seedCall(http.MethodPost, "/api/v1/issues/"+issue.Key+"/nodes/"+url.PathEscape("lens/"+lens.ID)+"/state", map[string]any{
		"state": "proposed",
	}, credPersonCookie, http.StatusOK)
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/nodes/" + url.PathEscape("lens/"+lens.ID) + "/settle",
		body:    map[string]any{"actor": c.actorMap()},
		bearer:  tok,
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_tuples WHERE who->>'id' = $1`, c.actorID),
	})
}

// runID is the uuid of this case's plan or step run: plan and step records are addressed by the
// uuid the daemon derives, and B and H build one case with one Seq, so both name the same run.
func (c *actorRowCase) runID(label string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%s", c.entry.ID, c.form, c.env.Seq, label)))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (c *actorRowCase) buildIssuePlan(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: prefix + "/issues/" + issue.Key + "/plans/" + c.runID("plan"),
		body: map[string]any{
			"generation": 1,
			"source":     "default",
			"tasks":      []map[string]any{{"id": "t1", "steps": []string{"implement"}}},
			"actor":      c.daemonActor(issue.Key),
		},
		sources: actorRowWorkflowSources,
	})
}

func (c *actorRowCase) stepBase(issueKey string) map[string]any {
	return map[string]any{
		"task":       "t1",
		"step":       1,
		"kind":       "step",
		"role":       "implementer",
		"type":       "implement",
		"agent":      "omp",
		"generation": 1,
		"actor":      c.daemonActor(issueKey),
	}
}

func (c *actorRowCase) seedDaemonStep(issueKey string) {
	c.t.Helper()
	proj, _, _ := strings.Cut(issueKey, "-")
	c.seedCall(http.MethodPut, "/api/v1/issues/"+issueKey+"/steps/"+c.runID("step"), map[string]any{
		"task":       "t1",
		"step":       1,
		"kind":       "step",
		"role":       "implementer",
		"type":       "implement",
		"agent":      "omp",
		"generation": 1,
		"actor":      actorRowSession("legion-daemon:" + proj),
	}, credSharedAgent, http.StatusOK)
}

func (c *actorRowCase) buildIssueStep(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/steps/" + c.runID("step"),
		body:    c.stepBase(issue.Key),
		sources: actorRowWorkflowSources,
	})
}

// buildIssueStepRating rates a retro run: only a retro's record takes a rating, a retro carries no
// type and its place is 0, and the rating route makes that record where start/end have not landed.
func (c *actorRowCase) buildIssueStepRating(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	body := c.stepBase(issue.Key)
	body["kind"] = "retro"
	body["step"] = 0
	delete(body, "type")
	body["rating"] = 4
	body["rating_reason"] = "Clean run"
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/steps/" + c.runID("step") + "/rating",
		body:    body,
		sources: actorRowWorkflowSources,
	})
}

func (c *actorRowCase) buildIssueStepExperiment(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	c.seedDaemonStep(issue.Key)
	body := c.stepBase(issue.Key)
	body["experiment"] = "exp-a"
	body["variant"] = "control"
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/steps/" + c.runID("step") + "/experiment",
		body:    body,
		sources: actorRowWorkflowSources,
	})
}

func (c *actorRowCase) buildIssueStepCommitSet(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	c.seedDaemonStep(issue.Key)
	body := c.stepBase(issue.Key)
	body["start_commit"] = idRefGitHubCommit
	body["end_commit"] = idRefGitHubRollbackCommit
	body["fix_check"] = "k1"
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/steps/" + c.runID("step") + "/commit-set",
		body:    body,
		sources: actorRowWorkflowSources,
	})
}

// buildIssueAttestation is the daemon's attestation of task t1 by place 1 of attester t1 in
// generation 1: the ordinary form names the issue's daemon (daemonActor), whose write B and H take.
func (c *actorRowCase) buildIssueAttestation(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: prefix + "/issues/" + issue.Key + "/attestations/1/t1/t1/1",
		body: map[string]any{
			"actor":       c.daemonActor(issue.Key),
			"step":        c.runID("step"),
			"entry":       0,
			"attempt":     0,
			"source_head": idRefGitHubCommit,
			"read_head":   idRefGitHubRollbackCommit,
			"verdict":     "pass",
		},
		sources: actorRowWorkflowSources,
	})
}

func (c *actorRowCase) buildLensInvoke(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/lenses",
		body:    map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "trade-off", "actor": c.actorMap()},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_nodes WHERE made_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildLensFinding() identifierBuiltRequest {
	issue := c.seedIssue()
	lens := c.seedLens(issue.Key, "trade-off")
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/nodes/" + url.PathEscape("lens/"+lens.ID) + "/findings",
		body:    map[string]any{"text": "Latency stays within budget.", "actor": c.actorMap()},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_nodes WHERE made_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildRiskWrite() identifierBuiltRequest {
	issue := c.seedIssue()
	lens := c.seedLens(issue.Key, "pre-mortem")
	return c.built(actorRowReq{
		path: "/api/v1/issues/" + issue.Key + "/risks",
		body: map[string]any{
			"lens":          lens.Address,
			"heading":       "Table lock under load",
			"early_warning": "Queue depth rises",
			"prevention":    "Keep the write non-blocking",
			"actor":         c.actorMap(),
		},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_nodes WHERE made_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildConstraintWrite() identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path: "/api/v1/issues/" + issue.Key + "/constraints",
		body: map[string]any{
			"standard":  "RFC 9110",
			"reference": "Section 5.5",
			"actor":     c.actorMap(),
		},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_nodes WHERE made_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildPointerWrite() identifierBuiltRequest {
	issue := c.seedIssue()
	lens := c.seedLens(issue.Key, "trade-off")
	return c.built(actorRowReq{
		path: "/api/v1/issues/" + issue.Key + "/nodes/" + url.PathEscape("lens/"+lens.ID) + "/pointers",
		body: map[string]any{
			"kind":   "has_kind",
			"action": "retarget",
			"from":   "dispatch://lens_kind/trade-off",
			"to":     "dispatch://lens_kind/botec",
			"actor":  c.actorMap(),
		},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_tuples WHERE who->>'id' = $1`, c.actorID),
	})
}

var (
	actorRowPremortemOnce     sync.Once
	actorRowPremortemMarkdown string
	actorRowPremortemRisks    int
)

func actorRowLoadPremortemFixture(t *testing.T) (string, int) {
	t.Helper()
	actorRowPremortemOnce.Do(func() {
		path := filepath.Join("..", "..", "..", "dispatch", "e2e", "fixtures", "acme-1098-premortem.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			panic(fmt.Sprintf("read premortem fixture %s: %v", path, err))
		}
		var capture struct {
			Document struct {
				Markdown string `json:"markdown"`
			} `json:"document"`
			Risks []struct {
				Index int `json:"index"`
			} `json:"risks"`
		}
		if err := json.Unmarshal(raw, &capture); err != nil {
			panic(fmt.Sprintf("decode premortem fixture %s: %v", path, err))
		}
		actorRowPremortemMarkdown = capture.Document.Markdown
		actorRowPremortemRisks = len(capture.Risks)
	})
	return actorRowPremortemMarkdown, actorRowPremortemRisks
}

func (c *actorRowCase) buildPremortemConvert() identifierBuiltRequest {
	issue := c.seedIssue()
	md, nRisks := actorRowLoadPremortemFixture(c.t)
	doc := c.seedDoc("/api/v1/issues/"+issue.Key, "graph-premortem.md", md)
	// The conversion retires the document, and the retirement states the document's node gone
	// dated at the node's made_at (graphstore's moved-state tuple), a time the seed wrote.
	c.recordSeedTime("graph_nodes.made_at", c.seedRowTime(
		`SELECT made_at FROM graph_nodes WHERE kind = 'artifact' AND id = (SELECT ref_key FROM artifacts WHERE id = $1::uuid)`, doc.ID))
	entries := make([]map[string]any, 0, nRisks)
	for i := range nRisks {
		entries = append(entries, map[string]any{
			"risk":   i,
			"checks": []string{},
			"reason": "Covered outside this tree.",
		})
	}
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/artifacts/" + doc.Slug + "/premortem-convert",
		body:    map[string]any{"prevented_by": entries, "actor": c.actorMap()},
		sources: actorRowGraphSources,
		stored:  c.storedCount(`SELECT count(*) FROM graph_nodes WHERE made_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildCheckResult(prefix string, dryRun bool) identifierBuiltRequest {
	issue := c.seedVerificationIssue()
	path := prefix + "/issues/" + issue.Key + "/results"
	stored := c.storedCount(`SELECT count(*) FROM check_results WHERE session = $1`, c.actorID)
	if dryRun {
		path += "/dry-run"
		stored = func(*testing.T, *identifierRoleStack, httpAnswer) {}
	}
	return c.built(actorRowReq{
		path:    path,
		body:    actorRowResultBody(c.actorMap()),
		sources: actorRowResultSources,
		stored:  stored,
	})
}

func (c *actorRowCase) buildResultRetractV1() identifierBuiltRequest {
	issue := c.seedVerificationIssue()
	id := c.seedResult(issue.Key, true)
	return c.built(actorRowReq{
		path:    "/api/v1/results/" + id + "/retract",
		body:    map[string]any{"reason": "Wrong commit.", "actor": c.actorMap()},
		sources: actorRowResultSources,
	})
}

func (c *actorRowCase) buildResultRetractV2() identifierBuiltRequest {
	issue := c.seedVerificationIssue()
	id := c.seedResult(issue.Key, true)
	return c.built(actorRowReq{
		path:    "/api/v2/results/" + id + "/state",
		body:    map[string]any{"state": "retracted", "reason": "Wrong commit.", "actor": c.actorMap()},
		sources: actorRowResultSources,
	})
}
