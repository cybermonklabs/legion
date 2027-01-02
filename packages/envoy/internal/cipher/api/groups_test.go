package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups"
)

const groupSyncAccount = "system:serviceaccount:cipher:workspace-groups"

// newGroupsServer is a test server whose BROKER_API_ACCOUNTS also names one in-cluster account for
// each caller the broker knows, the account's name the caller's, and whose broker keeps group
// members in the test database.
func newGroupsServer(t *testing.T) (*testServer, *groups.Directory) {
	t.Helper()
	var directory *groups.Directory
	ts := newTestServerWith(t, func(d *api.Deps) {
		directory = &groups.Directory{Pool: d.Machine.Store.Pool}
		d.Groups = directory
		for _, name := range api.KnownCallers() {
			d.APIAccounts[inCluster(callerAccount(name))] = ciphertest.Caller(t, name)
		}
	})
	if err := directory.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return ts, directory
}

func callerAccount(name string) string {
	if name == "group-sync" {
		return groupSyncAccount
	}
	return "system:serviceaccount:callers:" + name
}

func (ts *testServer) putGroups(t *testing.T, account string, body any) (int, string, []byte) {
	t.Helper()
	status, raw := ts.req(t, http.MethodPut, "/v1/groups", map[string]string{"Authorization": "Bearer " + ts.accountToken(t, account, "", time.Hour)}, body)
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &refusal)
	return status, refusal.Code, raw
}

func (ts *testServer) putGroupsRaw(t *testing.T, body []byte) (int, string, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPut, ts.URL+"/v1/groups", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+ts.accountToken(t, groupSyncAccount, "", time.Hour))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("PUT /v1/groups: %v", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &refusal)
	return response.StatusCode, refusal.Code, raw
}

func TestOnlyTheGroupSyncCallerSetsGroups(t *testing.T) {
	t.Parallel()
	ts, directory := newGroupsServer(t)
	body := map[string]any{"as_of": time.Now().Add(-time.Second), "groups": map[string][]string{"team@example.com": {"member@example.com"}}}
	callers := api.KnownCallers()
	if len(callers) < 2 {
		t.Fatalf("KnownCallers() = %v: enumerated too few callers to test", callers)
	}
	for _, name := range callers {
		if name == "group-sync" {
			continue
		}
		if status, code, raw := ts.putGroups(t, callerAccount(name), body); status != http.StatusForbidden || code != "ACCOUNT_LACKS_POWER" {
			t.Errorf("PUT /v1/groups as the %s caller = %d %s %s, want 403 ACCOUNT_LACKS_POWER: only group-sync sets groups", name, status, code, raw)
		}
	}
	if got := directory.View(); got.Revision != 0 || !got.AsOf.IsZero() {
		t.Fatalf("after every refused caller the directory is at revision %d as of %s, want none: a refused write wrote", got.Revision, got.AsOf)
	}
	if status, code, raw := ts.putGroups(t, groupSyncAccount, body); status != http.StatusOK {
		t.Fatalf("PUT /v1/groups as group-sync = %d %s %s, want 200", status, code, raw)
	}
}

func TestASetIsAnsweredWithItsRevisionAndAnOlderOneIsRefused(t *testing.T) {
	t.Parallel()
	ts, _ := newGroupsServer(t)
	asOf := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	set := map[string]any{"as_of": asOf, "groups": map[string][]string{"Team@Example.com": {"Member@Example.com"}, "empty@example.com": {}}}
	status, _, raw := ts.putGroups(t, groupSyncAccount, set)
	var answer struct {
		Revision int64 `json:"revision"`
		Changed  bool  `json:"changed"`
	}
	if err := json.Unmarshal(raw, &answer); status != http.StatusOK || err != nil || answer.Revision != 1 || !answer.Changed {
		t.Fatalf("first set = %d %s, want 200 at revision 1, changed", status, raw)
	}
	for _, at := range []time.Time{asOf, asOf.Add(-time.Second)} {
		status, code, raw := ts.putGroups(t, groupSyncAccount, map[string]any{"as_of": at, "groups": map[string][]string{}})
		var refusal struct {
			HeldAsOf time.Time `json:"held_as_of"`
		}
		if err := json.Unmarshal(raw, &refusal); status != http.StatusConflict || code != "GROUPS_OUTDATED" || err != nil || !refusal.HeldAsOf.Equal(asOf) {
			t.Errorf("a set read at %s, the held set read at %s = %d %s, want 409 GROUPS_OUTDATED with held_as_of %s", at, asOf, status, raw, asOf.Format(time.RFC3339Nano))
		}
	}
	var held int
	if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from group_member_lists`).Scan(&held); err != nil || held != 2 {
		t.Fatalf("after the refused sets the store holds %d groups (err %v), want 2: a refused set wrote", held, err)
	}
}

func TestASetReadWithinTheHeldSetsMicrosecondIsComparedAsTheStoreHoldsIt(t *testing.T) {
	t.Parallel()
	ts, directory := newGroupsServer(t)
	second := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	for _, row := range []struct {
		at     time.Time
		groups map[string][]string
		status int
	}{
		{second.Add(900 * time.Nanosecond), map[string][]string{"team@example.com": {"member@example.com"}}, http.StatusOK},
		{second.Add(899 * time.Nanosecond), map[string][]string{"team@example.com": {}}, http.StatusConflict},
		{second.Add(1900 * time.Nanosecond), map[string][]string{"team@example.com": {"other@example.com"}}, http.StatusOK},
		{second.Add(1001 * time.Nanosecond), map[string][]string{"team@example.com": {}}, http.StatusConflict},
	} {
		status, _, raw := ts.putGroups(t, groupSyncAccount, map[string]any{"as_of": row.at, "groups": row.groups})
		if status != row.status {
			t.Errorf("a set read at %s = %d %s, want %d", row.at.Format(time.RFC3339Nano), status, raw, row.status)
		}
	}
	if listed, _ := directory.Membership("team@example.com", "other@example.com"); !listed {
		t.Fatal("the held set is not the last one accepted")
	}
}

func TestABadSetIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	ts, directory := newGroupsServer(t)
	now := time.Now().UTC()
	cases := []struct {
		name string
		body any
		code string
	}{
		{"no as_of", map[string]any{"groups": map[string][]string{}}, "GROUPS_BODY"},
		{"no groups", map[string]any{"as_of": now}, "GROUPS_BODY"},
		{"null groups", map[string]any{"as_of": now, "groups": nil}, "GROUPS_BODY"},
		{"an unknown field", map[string]any{"as_of": now, "groups": map[string][]string{}, "group": "x"}, "GROUPS_BODY"},
		{"not an object", []string{"team@example.com"}, "GROUPS_BODY"},
		{"as_of ahead of the broker", map[string]any{"as_of": now.Add(5 * time.Minute), "groups": map[string][]string{}}, "GROUPS_AS_OF_AHEAD"},
		{"a group that is no address", map[string]any{"as_of": now, "groups": map[string][]string{"team": {"member@example.com"}}}, "GROUP_ADDRESS_INVALID"},
		{"a member that is no address", map[string]any{"as_of": now, "groups": map[string][]string{"team@example.com": {"member@example.com", "member"}}}, "GROUP_ADDRESS_INVALID"},
		{"null members", map[string]any{"as_of": now, "groups": map[string]any{"team@example.com": nil}}, "GROUP_MEMBERS_NULL"},
		{"one group named twice", map[string]any{"as_of": now, "groups": map[string][]string{"Team@Example.com": {"a@example.com"}, "team@example.com": {"b@example.com"}}}, "GROUP_NAMED_TWICE"},
	}
	for _, c := range cases {
		status, code, raw := ts.putGroups(t, groupSyncAccount, c.body)
		if status != http.StatusBadRequest || code != c.code {
			t.Errorf("%s: PUT /v1/groups = %d %s, want 400 %s", c.name, status, raw, c.code)
		}
	}
	valid := fmt.Sprintf(`{"as_of": %q, "groups": {"team@example.com": ["member@example.com"]}}`, now.Format(time.RFC3339Nano))
	withGroups := func(groups string) string {
		return fmt.Sprintf(`{"as_of": %q, "groups": %s}`, now.Format(time.RFC3339Nano), groups)
	}
	for name, row := range map[string]struct {
		raw    string
		status int
		code   string
	}{
		"a trailing ]":                   {valid + "]", http.StatusBadRequest, "GROUPS_BODY"},
		"a trailing ] and 9 MB after it": {valid + "]" + strings.Repeat(" ", 9<<20), http.StatusBadRequest, "GROUPS_BODY"},
		"a second object":                {valid + `{}`, http.StatusBadRequest, "GROUPS_BODY"},
		"9 MB of white space after it":   {valid + strings.Repeat(" ", 9<<20), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
		"groups that is a string":        {withGroups(`"team@example.com"`), http.StatusBadRequest, "GROUPS_BODY"},
		"members that are a string":      {withGroups(`{"team@example.com": "member@example.com"}`), http.StatusBadRequest, "GROUPS_BODY"},
		"one group named twice exactly":  {withGroups(`{"team@example.com": ["a@example.com"], "team@example.com": ["b@example.com"]}`), http.StatusBadRequest, "GROUP_NAMED_TWICE"},
		"as_of given twice": {fmt.Sprintf(`{"as_of": %q, "as_of": %q, "groups": {"team@example.com": ["member@example.com"]}}`,
			now.Add(-time.Second).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)), http.StatusBadRequest, "GROUPS_BODY"},
		"groups given twice": {valid[:len(valid)-1] + `, "groups": {}}`, http.StatusBadRequest, "GROUPS_BODY"},
		"as_of given twice, once in capitals": {fmt.Sprintf(`{"as_of": %q, "AS_OF": %q, "groups": {}}`,
			now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)), http.StatusBadRequest, "GROUPS_BODY"},
	} {
		if status, code, answer := ts.putGroupsRaw(t, []byte(row.raw)); status != row.status || code != row.code {
			t.Errorf("%s: PUT /v1/groups = %d %.200s, want %d %s", name, status, answer, row.status, row.code)
		}
	}
	large := make([]string, 0, 450_000)
	for i := range cap(large) {
		large = append(large, fmt.Sprintf("m%06d@example.com", i))
	}
	if status, code, raw := ts.putGroups(t, groupSyncAccount, map[string]any{"as_of": now, "groups": map[string][]string{"team@example.com": large}}); status != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
		t.Errorf("a set of 9 MB, past the limit: PUT /v1/groups = %d %.200s, want 413 REQUEST_TOO_LARGE", status, raw)
	}
	if got := directory.View(); got.Revision != 0 || !got.AsOf.IsZero() {
		t.Fatalf("after the refused sets the directory is at revision %d as of %s, want none: a refused set wrote", got.Revision, got.AsOf)
	}
}

func TestABrokerThatKeepsNoGroupMembersRefusesASet(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(groupSyncAccount)] = ciphertest.Caller(t, "group-sync")
	})
	status, code, raw := ts.putGroups(t, groupSyncAccount, map[string]any{"as_of": time.Now(), "groups": map[string][]string{}})
	if status != http.StatusServiceUnavailable || code != "GROUPS_OFF" {
		t.Fatalf("PUT /v1/groups to a broker with no Groups = %d %s, want 503 GROUPS_OFF", status, raw)
	}
}
