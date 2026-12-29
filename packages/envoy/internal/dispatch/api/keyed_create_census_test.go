//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
)

func createProofCensus(t *testing.T, routes []apiRoute, fixtures []createProofFixture) {
	t.Helper()
	byRoute := map[string][]createProofFixture{}
	seen := map[string]bool{}
	for _, fixture := range fixtures {
		name := fixture.Route + "/" + fixture.Variant
		if seen[name] {
			t.Errorf("duplicate create fixture %s", name)
		}
		seen[name] = true
		if fixture.Setup == nil && fixture.SetupExternal == nil || fixture.Source == "" || len(fixture.Primary)+len(fixture.ExternalPrimary) == 0 || fixture.Status < 200 || fixture.Status >= 300 {
			t.Errorf("invalid successful-create fixture %s", name)
		}
		if (fixture.ExpectEvents == nil) == (fixture.EventAbsence == "") {
			t.Errorf("create fixture %s must set exactly one of ExpectEvents and EventAbsence", name)
		}
		byRoute[fixture.Route] = append(byRoute[fixture.Route], fixture)
	}
	for name, reason := range createProofNonCreatingSteps {
		found := false
		for _, step := range tourSteps() {
			if step.Method+" "+step.Pattern+": "+step.Name == name {
				found = true
				break
			}
		}
		if !found || reason == "" {
			t.Errorf("noncreating tour step %s has no mounted fixture or reason", name)
		}
		t.Logf("keyed-create-noncreating-variant %s: %s", name, reason)
	}
	noncreates := createProofNonCreates()
	conflicts := map[string]string{}
	mounted := map[string]bool{}
	keyed, creates := 0, 0
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if !keyedMethod(route) {
			continue
		}
		mounted[name] = true
		keyed++
		entry := map[string]any{"route": name}
		cases := byRoute[name]
		switch {
		case len(cases) > 0:
			creates++
			entry["classification"] = "create"
			var variants []map[string]any
			for _, fixture := range cases {
				variants = append(variants, map[string]any{"variant": fixture.Variant, "status": fixture.Status, "primary_tables": fixture.Primary, "external_primary_tables": fixture.ExternalPrimary, "fixture_source": fixture.Source, "natural_identity": fixture.NaturalIdentity, "expects_events": fixture.ExpectEvents != nil, "event_absence": fixture.EventAbsence})
			}
			entry["fixtures"] = variants
			if noncreates[name] != "" || conflicts[name] != "" {
				t.Errorf("%s is both a create and an exclusion/conflict", name)
			}
		case noncreates[name] != "":
			entry["classification"], entry["reason"] = "noncreate", noncreates[name]
		case conflicts[name] != "":
			entry["classification"], entry["reason"] = "unresolved-create-boundary", conflicts[name]
			t.Errorf("%s: %s; no passing create evidence is supplied for this unresolved route", name, conflicts[name])
		default:
			entry["classification"] = "UNACCOUNTED"
			t.Errorf("keyed route %s has neither a successful semantic-create fixture nor an explicit noncreate reason", name)
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("keyed-create-census %s", encoded)
	}
	for _, name := range slices.Sorted(maps.Keys(byRoute)) {
		if !mounted[name] {
			t.Errorf("create fixture names an absent or unkeyed route %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(noncreates)) {
		if !mounted[name] {
			t.Errorf("noncreate census names an absent or unkeyed route %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(conflicts)) {
		if !mounted[name] {
			t.Errorf("create conflict names an absent or unkeyed route %s", name)
		}
	}
	if creates == 0 || keyed == 0 {
		t.Fatal("the full registry census accounted for no keyed creates")
	}
	t.Logf("keyed-create-census-summary %s", fmt.Sprintf(`{"keyed_routes":%d,"create_routes":%d,"fixtures":%d}`, keyed, creates, len(fixtures)))
}

func createProofNonCreates() map[string]string {
	return map[string]string{
		"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report": "completes the existing removal request with its report; it returns 204 and creates no new request",
		"PUT /api/v2/projects/{key}/legion/daemon":                               "replaces the existing project's daemon URL setting",
		"DELETE /api/v2/projects/{key}/legion/daemon":                            "removes the existing project's daemon URL setting",
		"PUT /api/v2/settings/delivery":                                          "replaces the deployment's delivery settings singleton",
		"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":           "ends the existing ask wait with its received or superseded disposition, or ends an existing task wait; it creates no new wait",

		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":                "keepDecision sets facts of an existing decision; decision_keeps is its state projection",
		"POST /api/v1/asks/{id}/decline":                                    "declineAsk closes the existing question; approval asks are refused, so no review is created",
		"POST /api/v1/asks/{id}/resolve":                                    "resolveAsk changes existing ask resolution and its block-state projection",
		"POST /api/v1/comments/{id}/reject":                                 "rejectComment updates the existing suggestion mark; unlike accept it calls no NamedVersion",
		"POST /api/v1/comments/{id}/reopen":                                 "reopenComment changes the existing root thread and its mark; no comment or delivery attempt is created",
		"POST /api/v1/comments/{id}/resolve":                                "resolveComment changes existing thread resolution and mark; no comment or delivery attempt is created",
		"POST /api/v1/credential-grants/{id}/revoke":                        "revokeCredentialGrant revokes the existing broker grant without minting another",
		"POST /api/v1/credential-requests/machine-lookup":                   "lookupMachineCredential reads an existing broker request by confirmation code",
		"POST /api/v1/credential-requests/{id}/deny":                        "denyCredentialRecord denies the existing broker request; approval is separately classified",
		"POST /api/v1/credential-requests/{id}/dismiss":                     "dismissCredentialRecord dismisses the existing expired broker request",
		"POST /api/v1/issues/{key}/claim":                                   "claimIssue sets an existing issue's holder; claim state is not another issue or work record",
		"POST /api/v1/issues/{key}/nodes/{id}/pointers":                     "writePointer asserts or retracts a relation between existing nodes, not a logical node",
		"POST /api/v1/issues/{key}/nodes/{id}/settle":                       "settleNode sets a state tuple on an existing node and appends no event",
		"POST /api/v1/issues/{key}/nodes/{id}/state":                        "writeNodeStateRoute changes existing node or subtree state without creating a node",
		"POST /api/v1/issues/{key}/results/dry-run":                         "result dry-run validates and renders without a check_results insert",
		"POST /api/v1/machine-logins/{id}/revoke":                           "revokeMachineLogin revokes the existing login and enrolled sessions",
		"POST /api/v1/markdown/file-round-trip":                             "file parse/render computation; no document, version, or domain record",
		"POST /api/v1/markdown/round-trip":                                  "Markdown parse/render computation; no document, version, or domain record",
		"POST /api/v1/me/inbox/dismiss":                                     "dismissInbox writes caller bookkeeping on existing threads",
		"POST /api/v1/me/inbox/dismiss-by-type":                             "dismissInboxByType writes caller bookkeeping on existing thread types",
		"POST /api/v1/me/inbox/read":                                        "markInboxRead writes caller positions and reply-read marks on existing threads",
		"POST /api/v1/me/inbox/read-by-type":                                "markInboxReadByType writes caller positions on existing thread types",
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":            "accepts the existing delivery attempt; no new attempt or reply",
		"POST /api/v1/projects/{key}/related":                               "answerRelated computes related items without issue/ask/suggestion/related_checks creation; term statistics are derived bookkeeping",
		"POST /api/v1/signins/{id}/revoke":                                  "revokes the existing sign-in and tokens without minting replacements",
		"PATCH /api/v1/artifacts/{id}":                                      "renames the existing document while retaining its id, slug, content, and versions",
		"PATCH /api/v1/me/agent-tokens/{id}":                                "updateAgentTokenScopesFrom changes existing token scopes while retaining identity and expiry",
		"PATCH /api/v1/priorities/{id}":                                     "patchPriorityFrom changes existing priority attributes; facts/events are its history",
		"POST /api/v1/agents/{session_id}/interrupts":                       "createAgentInterrupt stops an existing turn and withdraws existing attempts; withdrawal receipts are not new messages",
		"POST /api/v1/artifacts/{id}/restores":                              "restoreArtifact always refuses RESTORE_NOT_AVAILABLE without marks, asks, versions, or events",
		"POST /api/v1/issues/{key}/result-carries/dry-run":                  "dryRunResultCarry renders without a result or event insert",
		"POST /api/v2/agents/{session_id}/interrupts":                       "createAgentInterrupt stops an existing turn and withdraws existing attempts; withdrawal receipts are not new messages",
		"POST /api/v2/artifacts/{id}/restores":                              "restoreArtifact always refuses RESTORE_NOT_AVAILABLE without marks, asks, versions, or events",
		"POST /api/v2/issues/{key}/result-carries/dry-run":                  "dryRunResultCarry renders without a result or event insert",
		"POST /api/v2/issues/{key}/results/dry-run":                         "result dry-run validates and renders without a check_results insert",
		"POST /api/v2/machine-login-lookups":                                "lookupMachineLoginV2 reads an existing broker request and explicitly writes nothing",
		"POST /api/v2/markdown-file-round-trips":                            "file parse/render computation; no document, version, or domain record",
		"POST /api/v2/markdown-round-trips":                                 "Markdown parse/render computation; no document, version, or domain record",
		"POST /api/v2/projects/{key}/related-searches":                      "answerRelated computes related items without issue/ask/suggestion/related_checks creation",
		"PATCH /api/v2/artifacts/{id}":                                      "renames the existing document while retaining its id, slug, content, and versions",
		"PATCH /api/v2/me/agent-tokens/{id}":                                "updateAgentTokenScopesFrom changes existing token scopes while retaining identity and expiry",
		"PATCH /api/v2/me/marks":                                            "writes caller read/dismissal bookkeeping on existing marked objects",
		"PATCH /api/v2/me/marks/{kind}/{id}":                                "writes caller bookkeeping on the named existing target",
		"PATCH /api/v2/priorities/{id}":                                     "changes existing priority attributes; facts/events are its history",
		"PATCH /api/v2/projects/{key}":                                      "replaces settings of the existing project; no project, issue, document, or source creation",
		"PUT /api/v2/asks/{id}/followers/{session_id}":                      "establishes a relation between the existing ask and session; no ask or delivery attempt creation",
		"PUT /api/v2/going-requests/{id}/cancellation":                      "stops the existing answer; creates no Going request or run",
		"PUT /api/v2/going-runs/{id}/state":                                 "stops the existing run and releases its lease; run events record the transition",
		"PUT /api/v2/issues/{key}/claim":                                    "sets the existing issue's holder; an identical holder claim writes nothing",
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state":               "sets existing decision kept_by/kept_text_sum facts; decision_keeps is their projection",
		"PUT /api/v2/issues/{key}/role-holder-session-set":                  "replaces existing issue role-to-session relationship state, not workflow runs",
		"PUT /api/v2/issues/{key}/role-holder-set":                          "replaces existing issue role-holder relationship state, not workflow runs",
		"PUT /api/v2/members/{email}":                                       "updates member_kind only on an existing people row; unknown person is refused",
		"PUT /api/v2/messages/{id}/deliveries/{attempt}/state":              "accepts the named existing delivery attempt without another attempt or reply",
		"PUT /api/v2/projects/{key}/access":                                 "changes visibility/owner of an existing project without creating a project or person",
		"PUT /api/v2/projects/{key}/access/persons/{email}":                 "sets project-person membership relation, not a new person or project",
		"PUT /api/v2/projects/{key}/controller":                             "replaces existing project controller binding and revision; singleton row is settings state",
		"PUT /api/v2/settings/new-issue":                                    "replaces deployment defaults; singleton persistence does not file an issue",
		"DELETE /api/v2/artifacts/{id}":                                     "removes untouched existing document and appends artifact.removed without replacement",
		"DELETE /api/v2/asks/{id}/followers/{session_id}":                   "removes the existing ask-follow relation",
		"DELETE /api/v2/credential-grants/{id}":                             "revokes existing broker grant without minting another credential",
		"DELETE /api/v2/issues/{key}/claim":                                 "releases existing claim; already unclaimed issue writes nothing",
		"DELETE /api/v2/machine-logins/{id}":                                "revokes existing login and enrolled sessions",
		"DELETE /api/v2/me/agent-tokens/{id}":                               "revokes existing token while retaining identity and first revoked_at",
		"DELETE /api/v2/me/github-account":                                  "ends existing GitHub generation and clears tokens/proofs without replacement",
		"DELETE /api/v2/me/push-subscriptions/{id}":                         "removes the existing browser endpoint registration",
		"DELETE /api/v2/me/signins/{id}":                                    "ends existing sign-in and tokens without replacement",
		"DELETE /api/v2/priorities/{id}":                                    "marks existing priority gone; facts/events are its history",
		"DELETE /api/v2/projects/{key}/access/persons/{email}":              "removes existing access relation; revocation obligations are bookkeeping",
		"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": "removes existing source and projected components without replacement",
		"DELETE /api/v2/settings/new-issue":                                 "removes stored defaults so environment defaults apply; no issue creation",
	}
}
