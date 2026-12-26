package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type keyedReplayInventoryException struct {
	sight    sightClass
	also     sightClass
	reason   string
	knownGap bool
}

func (e keyedReplayInventoryException) allows(sight sightClass) bool {
	return sight == e.sight || e.also != 0 && sight == e.also
}
func keyedReplayInventoryExceptions() map[string]keyedReplayInventoryException {
	return map[string]keyedReplayInventoryException{
		"POST /api/v1/me/agent-tokens":                          {sight: sightOwn, reason: "A minted credential is not kept; the key belongs to its authenticated login."},
		"POST /api/v2/me/agent-tokens":                          {sight: sightOwn, reason: "A minted credential is not kept; the key belongs to its authenticated login."},
		"PATCH /api/v1/me/agent-tokens/{id}":                    {sight: sightOwn, reason: "Personal token metadata belongs to the key's authenticated login, not a project."},
		"PATCH /api/v2/me/agent-tokens/{id}":                    {sight: sightOwn, reason: "Personal token metadata belongs to the key's authenticated login, not a project."},
		"DELETE /api/v2/me/agent-tokens/{id}":                   {sight: sightOwn, reason: "The caller's token-revocation receipt contains no project content."},
		"DELETE /api/v2/me/github-account":                      {sight: sightOwn, reason: "The caller's account-disconnection receipt contains no project content."},
		"POST /api/v1/me/push-subscriptions":                    {sight: sightOwn, reason: "A browser registers its own device; its receipt contains no project content."},
		"POST /api/v2/me/push-subscriptions":                    {sight: sightOwn, reason: "A browser registers its own device; its receipt contains no project content."},
		"DELETE /api/v2/me/push-subscriptions/{id}":             {sight: sightOwn, reason: "A browser's device-removal receipt contains no project content."},
		"POST /api/v1/signins/{id}/revoke":                      {sight: sightOwn, reason: "The caller's sign-in revocation receipt contains no project content."},
		"DELETE /api/v2/me/signins/{id}":                        {sight: sightOwn, reason: "The caller's sign-in revocation receipt contains no project content."},
		"POST /api/v1/machine-logins/{id}/revoke":               {sight: sightOwn, reason: "The broker-owned revocation receipt contains no Dispatch project content."},
		"DELETE /api/v2/machine-logins/{id}":                    {sight: sightOwn, reason: "The broker-owned revocation receipt contains no Dispatch project content."},
		"POST /api/v1/credential-grants/{id}/revoke":            {sight: sightOpenOnly, reason: "The broker-owned grant-revocation receipt contains no Dispatch project content."},
		"POST /api/v1/credential-requests/machine-lookup":       {sight: sightOpenOnly, reason: "The caller supplies a broker confirmation code; the route still refuses restricted members before replay."},
		"POST /api/v1/credential-requests/{id}/approve":         {sight: sightOpenOnly, reason: "Credential approval belongs to the broker; the route still refuses restricted members before replay."},
		"POST /api/v1/credential-requests/{id}/deny":            {sight: sightOpenOnly, reason: "Credential denial belongs to the broker; the route still refuses restricted members before replay."},
		"POST /api/v1/credential-requests/{id}/dismiss":         {sight: sightOpenOnly, reason: "Credential dismissal belongs to the broker; the route still refuses restricted members before replay."},
		"DELETE /api/v2/credential-grants/{id}":                 {sight: sightOpenOnly, reason: "The broker-owned grant-revocation receipt contains no Dispatch project content."},
		"PUT /api/v2/credential-requests/{id}/state":            {sight: sightOpenOnly, reason: "Credential decisions belong to the broker; the route still refuses restricted members before replay."},
		"POST /api/v2/machine-login-lookups":                    {sight: sightOpenOnly, reason: "The caller supplies a broker confirmation code; the route still refuses restricted members before replay."},
		"PUT /api/v2/members/{email}":                           {sight: sightOpenOnly, reason: "Deployment membership metadata is served only while the caller passes the open-member gate."},
		"PUT /api/v2/settings/new-issue":                        {sight: sightOpenOnly, reason: "Deployment defaults are served only while the caller passes the open-member gate."},
		"DELETE /api/v2/settings/new-issue":                     {sight: sightOpenOnly, reason: "The deployment-default removal receipt contains no project content."},
		"POST /api/v1/me/inbox/read":                            {sight: sightFiltered, reason: "The caller's own read-mark counts remain kept; saved own-mark answers are not changed here."},
		"POST /api/v1/me/inbox/read-by-type":                    {sight: sightFiltered, reason: "The caller's own typed read-mark counts remain kept; saved own-mark answers are not changed here."},
		"POST /api/v1/me/inbox/dismiss":                         {sight: sightFiltered, reason: "The caller's own dismiss-mark counts remain kept; saved own-mark answers are not changed here."},
		"POST /api/v1/me/inbox/dismiss-by-type":                 {sight: sightFiltered, reason: "The caller's own typed dismiss-mark counts remain kept; saved own-mark answers are not changed here."},
		"PATCH /api/v2/me/marks":                                {sight: sightFiltered, reason: "The caller's own bulk-mark receipt remains kept; saved own-mark answers are not changed here."},
		"PATCH /api/v2/me/marks/{kind}/{id}":                    {sight: sightFiltered, reason: "The keyed layer rechecks requireMarkTarget; the caller's saved own-mark answer remains kept."},
		"POST /api/v1/markdown/round-trip":                      {sight: sightDeployment, reason: "The answer is computed only from the submitted markdown and reads no stored content."},
		"POST /api/v1/markdown/file-round-trip":                 {sight: sightDeployment, reason: "The answer is computed only from the submitted file and reads no stored content."},
		"POST /api/v2/markdown-round-trips":                     {sight: sightDeployment, reason: "The answer is computed only from the submitted markdown and reads no stored content."},
		"POST /api/v2/markdown-file-round-trips":                {sight: sightDeployment, reason: "The answer is computed only from the submitted file and reads no stored content."},
		"POST /api/v1/live/_test/disconnect":                    {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v2/_test/live/disconnect":                    {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v1/live/_test/rotate":                        {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v2/_test/live/rotate":                        {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v1/writes/_test/slow":                        {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v2/_test/writes/slow":                        {sight: sightDeployment, reason: "The test hook's acknowledgement contains no row content."},
		"POST /api/v1/settings/new-issue/_test":                 {sight: sightDeployment, reason: "The test hook answers only deployment defaults supplied to that process."},
		"POST /api/v2/_test/settings/new-issue":                 {sight: sightDeployment, reason: "The test hook answers only deployment defaults supplied to that process."},
		"POST /api/v1/agents/{session_id}/stream/_test/publish": {sight: sightDeployment, reason: "The test hook's publish acknowledgement contains no session content."},
		"POST /api/v2/_test/agents/{session_id}/stream/publish": {sight: sightDeployment, reason: "The test hook's publish acknowledgement contains no session content."},
		"POST /api/v1/artifacts/_test/quiesce":                  {sight: sightDeployment, reason: "The test hook's acknowledgement contains no document content."},
		"POST /api/v2/_test/artifacts/quiesce":                  {sight: sightDeployment, reason: "The test hook's acknowledgement contains no document content."},
		"POST /api/v1/github/_test/age":                         {sight: sightDeployment, reason: "The test hook changes stored timestamps and its acknowledgement contains no repository content."},
		"POST /api/v2/_test/github/age":                         {sight: sightDeployment, reason: "The test hook changes stored timestamps and its acknowledgement contains no repository content."},
		"POST /api/v1/priorities":                               {sight: sightUntilPrivate, also: sightOpenOnly, reason: "refuses a limited member before the key is looked up; INFRA-10020 filters names in the answer"},
		"PATCH /api/v1/priorities/{id}":                         {sight: sightUntilPrivate, also: sightOpenOnly, reason: "refuses a limited member before the key is looked up; INFRA-10020 filters names in the answer"},
		"POST /api/v2/priorities":                               {sight: sightUntilPrivate, also: sightOpenOnly, reason: "refuses a limited member before the key is looked up; INFRA-10020 filters names in the answer"},
		"PATCH /api/v2/priorities/{id}":                         {sight: sightUntilPrivate, also: sightOpenOnly, reason: "refuses a limited member before the key is looked up; INFRA-10020 filters names in the answer"},
		"DELETE /api/v2/priorities/{id}":                        {sight: sightUntilPrivate, also: sightOpenOnly, reason: "refuses a limited member before the key is looked up; INFRA-10020 filters names in the answer"},
		"POST /api/v1/deploys":                                  {sight: sightOpenOnly, reason: "INFRA-10020 supplies the check of the saved deploy", knownGap: true},
		"POST /api/v2/deploys":                                  {sight: sightOpenOnly, reason: "INFRA-10020 supplies the check of the saved deploy", knownGap: true},
		"POST /api/v1/agents/{session_id}/interrupts":           {sight: sightUntilPrivate, reason: "The current admission still closes while any project is private; live-surface integration supplies session-specific stored-answer authorization before opening it.", knownGap: true},
		"POST /api/v2/agents/{session_id}/interrupts":           {sight: sightUntilPrivate, reason: "The current admission still closes while any project is private; live-surface integration supplies session-specific stored-answer authorization before opening it.", knownGap: true},
	}
}

func keyedReplayInventoryAnswer(t *testing.T, shape any) []byte {
	t.Helper()
	encoded, err := json.Marshal(shape)
	if err != nil {
		t.Fatal(err)
	}
	var answer map[string]any
	if err := json.Unmarshal(encoded, &answer); err != nil || answer == nil {
		return encoded
	}
	for _, name := range []string{"id", "key", "search_id"} {
		if _, present := answer[name].(string); present {
			answer[name] = "00000000-0000-4000-8000-000000000195"
		}
	}
	for _, name := range []string{"artifact", "issue", "ask", "message"} {
		if nested, object := answer[name].(map[string]any); object {
			for _, identity := range []string{"id", "key"} {
				if _, present := nested[identity].(string); present {
					nested[identity] = "00000000-0000-4000-8000-000000000195"
				}
			}
		}
	}
	encoded, err = json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func keyedReplayInventorySource(t *testing.T, route apiRoute, request *http.Request) string {
	t.Helper()
	if relation, id := keyedPathSource(request); relation != "" && id != "" && keyedSourceColumn(relation) != "" {
		return "path:" + relation
	}
	if route.AuthorizeStoredAnswer != nil {
		return "stored-answer authorization"
	}
	shape := route.shape()
	answers := append([]routeAnswer{{Status: shape.Status, Body: shape.Response}}, shape.Also...)
	var sources []string
	for _, answer := range answers {
		if answer.Status < 200 || answer.Status >= 300 {
			continue
		}
		relation, id := keyedResponseSource(request, answer.Status, keyedReplayInventoryAnswer(t, answer.Body))
		if relation == "" || id == "" || keyedSourceColumn(relation) == "" {
			return ""
		}
		recovered, source := keyedRecoverySource(heldRequestKey{sourceRelation: relation, sourceID: id})
		if recovered != relation || source != id {
			t.Fatalf("the stored response source %s:%s is not recovered: %s:%s", relation, id, recovered, source)
		}
		sources = append(sources, relation)
	}
	if len(sources) == 0 {
		return ""
	}
	return "stored-answer:" + strings.Join(sources, ",")
}

func TestEveryMountedKeyedRouteHasAReplaySecuritySource(t *testing.T) {
	t.Parallel()
	exceptions := keyedReplayInventoryExceptions()
	used := map[string]bool{}
	var knownGaps []string
	versions := map[apiVersion]int{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if !keyedMethod(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		versions[route.Version]++
		t.Run(name, func(t *testing.T) {
			path := routeProbePath(route.Pattern)
			for _, wildcard := range patternWildcards(route.Pattern) {
				path = strings.ReplaceAll(path, "{"+wildcard+"}", "inventory")
			}
			checked := false
			mux := http.NewServeMux()
			mux.HandleFunc(name, withMountedRoute(route, loneCRWarner{}, func(w http.ResponseWriter, request *http.Request) {
				checked = true
				if source := keyedReplayInventorySource(t, route, request); source != "" {
					if _, stale := exceptions[name]; stale {
						used[name] = true
						t.Errorf("stale keyed replay exception %s: the route now has %s; remove its exception", name, source)
					}
					t.Logf("%s: %s", name, source)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if exception, known := exceptions[name]; known {
					used[name] = true
					if exception.reason == "" || !exception.allows(route.Sight) {
						t.Errorf("%s: exception needs %s and a reason; current admission is %s", name, exception.sight, route.Sight)
					} else if exception.knownGap {
						knownGaps = append(knownGaps, name)
						t.Logf("KEYED_REPLAY_KNOWN_GAP %s (%s): %s", name, route.Sight, exception.reason)
					} else {
						t.Logf("%s: %s", name, exception.reason)
					}
					return
				}
				missing, err := json.Marshal(struct {
					Method   string `json:"method"`
					Pattern  string `json:"pattern"`
					Sight    string `json:"sight"`
					Resource string `json:"resource"`
					Response string `json:"response"`
				}{route.Method, route.Pattern, route.Sight.String(), route.Resource, fmt.Sprintf("%T", route.Shape.Response)})
				if err != nil {
					t.Fatal(err)
				}
				t.Errorf("KEYED_REPLAY_SOURCE_MISSING %s", missing)
				w.WriteHeader(http.StatusNoContent)
			}))
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(route.Method, path, nil))
			if !checked {
				t.Fatal("the declared keyed route was not exercised through its mounted method and pattern")
			}
		})
	}
	for _, version := range []apiVersion{apiV1, apiV2} {
		if versions[version] == 0 {
			t.Errorf("api v%d has no inventoried keyed routes", version)
		}
	}
	slices.Sort(knownGaps)
	t.Logf("KEYED_REPLAY_KNOWN_GAPS count=%d routes=%v", len(knownGaps), knownGaps)
	for name := range exceptions {
		if !used[name] {
			t.Errorf("unused keyed replay exception %s: remove it or classify its mounted source", name)
		}
	}
}
