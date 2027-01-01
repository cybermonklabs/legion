package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// restoredPod is the entry of one pod, whose session its entry fixes, so that it needs no registration.
type restoredPod struct {
	account, person, project, session string
}

func (p restoredPod) entry() string {
	return p.account + "=" + p.project + "=" + p.person + "=" + p.session
}

const (
	keptProject = "KEPT"

	afterRestorePrinted = `access tokens ended: 4
read tokens ended: 1
result grants deleted: 1
approve grants deleted: 1
kept answers "full member" deleted: 3
kept answers "not held" deleted: 2
kept answers about projects deleted: 1
group member lists deleted: 1
group members' set forgotten: 1
`
)

func TestARestoredBrokerDatabaseGivesNothingBack(t *testing.T) {
	t.Parallel()
	loser := restoredPod{"system:serviceaccount:example-ns:example-loser", "loses@example.com", privateProject, "example-loser-session"}
	limited := restoredPod{"system:serviceaccount:example-ns:example-limited", "limited@example.com", "", "example-limited-session"}
	held := restoredPod{"system:serviceaccount:example-ns:example-held", "held@example.com", "", "example-held-session"}

	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	seen := projectaccesstest.Row{Visibility: "private", Owner: privateOwner, Listed: []string{loser.person}}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{privateProject: seen, keptProject: seen},
		map[string]string{loser.person: projectaccess.MemberFull, limited.person: projectaccess.MemberFull, held.person: projectaccess.MemberFull})
	dispatch.SetHeld(held.person, true)
	binary, giveUp := brokerGivingUp(t)
	start := func(databaseURL string) *brokerProcess {
		t.Helper()
		env := append(projectAccessEnv(t, databaseURL, cluster, github, dispatch),
			"BROKER_EXCHANGE_ACCOUNTS="+strings.Join([]string{loser.entry(), limited.entry(), held.entry()}, " "), giveUp)
		return startBroker(t, brokerOptions{Binary: binary, Env: env})
	}
	stop := func(broker *brokerProcess) {
		t.Helper()
		broker.Terminate(t)
		if err := broker.AwaitExit(t); err != nil {
			t.Fatalf("the broker at %s exited %v when stopped:\n%s", broker.Addr, err, broker.Log())
		}
	}
	key := proofKey(t)
	trade := func(broker *brokerProcess, pod restoredPod) (int, map[string]any) {
		t.Helper()
		return newLiveBroker(broker.Addr, key).exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, pod.account, exchangeAudience, uuid.NewString()), pod.session))
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	active := func(broker *brokerProcess, token string) bool {
		t.Helper()
		status, answer := newLiveBroker(broker.Addr, key).introspect(t, token, apiToken)
		if status != http.StatusOK {
			t.Fatalf("introspection = %d %v, want 200", status, answer)
		}
		return answer["active"] == true
	}

	liveURL := storetest.URL(t)
	first := start(liveURL)
	tokens := map[string]string{}
	for _, pod := range []restoredPod{loser, limited} {
		status, body := trade(first, pod)
		token, _ := body["access_token"].(string)
		if status != http.StatusOK || token == "" {
			t.Fatalf("%s's trade before the backup = %d %v, want a token", pod.person, status, body)
		}
		tokens[pod.person] = token
	}
	quietKey, busyKey := proofKey(t), proofKey(t)
	_, quiet := newLiveBroker(first.Addr, quietKey).machineLoginAs(t, quietKey, apiToken, loser.person, "example-quiet-box")
	_, busy := newLiveBroker(first.Addr, busyKey).machineLoginAs(t, busyKey, apiToken, loser.person, "example-busy-box")
	if status, body := trade(first, held); status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
		t.Fatalf("the trade of %s, whom Dispatch holds = %d %v, want 400 %s", held.person, status, body, oauthwire.MembershipHeld)
	}
	stop(first)
	tellGroupsInDatabase(t, liveURL, map[string][]string{restoredGroup: {loser.person}})
	if lists, told := groupSetOf(t, liveURL); lists != 1 || !told {
		t.Fatalf("the backup holds %d group lists, told %t; want the one a sync told", lists, told)
	}
	if standing := keptAnswers(t, liveURL); standing != (kept{full: 3, notHeld: 2, held: 1, projects: 1, rights: 4}) {
		t.Fatalf("the backup keeps %+v, want three full members, one of them held, an answer about the project and four tokens", standing)
	}
	backedUp, err := url.Parse(liveURL)
	if err != nil {
		t.Fatal(err)
	}
	restoredURL := testdb.DatabaseOn(t, liveURL, strings.TrimPrefix(backedUp.Path, "/"), "broker_restored")
	addOneOfEachGrant(t, restoredURL)

	second := start(liveURL)
	status, answered := refreshed(t, newLiveBroker(second.Addr, busyKey), busy)
	busy, _ = answered["refresh_token"].(string)
	if status != http.StatusOK || busy == "" {
		t.Fatalf("the refresh of a machine login after the backup = %d %v, want 200 with a new refresh token", status, answered)
	}
	seen.Listed = nil
	dispatch.SetRow(privateProject, seen)
	dispatch.SetMemberKind(limited.person, projectaccess.MemberRestricted)
	loss := func(fields map[string]any) map[string]any {
		fields["id"], fields["recorded_at"] = uuid.NewString(), time.Now().UTC().Format(time.RFC3339Nano)
		return fields
	}
	status, told := newLiveBroker(second.Addr, key).send(t, brokerHTTP, jsonCall(t, "/v1/access-losses", map[string]any{"losses": []map[string]any{
		loss(map[string]any{"person": loser.person, "project": privateProject}),
		loss(map[string]any{"person": limited.person, "limited": true}),
	}}, apiToken))
	if status != http.StatusNoContent {
		t.Fatalf("the note of both losses = %d %s, want 204", status, told)
	}
	for person, token := range tokens {
		if active(second, token) {
			t.Fatalf("%s's token is good after the loss, want it ended", person)
		}
	}
	stop(second)

	if printed := runWithDatabase(t, binary, restoredURL, 0, afterRestoreCommand); printed != afterRestorePrinted {
		t.Errorf("broker %s printed\n%s\nwant\n%s", afterRestoreCommand, printed, afterRestorePrinted)
	}
	if standing := keptAnswers(t, restoredURL); standing != (kept{held: 1}) {
		t.Errorf("the restored database keeps %+v after broker %s, want only that %s is held", standing, afterRestoreCommand, held.person)
	}
	if lists, told := groupSetOf(t, restoredURL); lists != 0 || told {
		t.Errorf("the restored database holds %d group lists, told %t, after broker %s; want none, told by no sync", lists, told, afterRestoreCommand)
	}

	dispatch.SetDown(true)
	restored := []*brokerProcess{start(restoredURL), start(restoredURL)}
	for _, broker := range restored {
		for person, token := range tokens {
			if active(broker, token) {
				t.Errorf("%s's token of the backup is good at %s, want it ended", person, broker.Addr)
			}
		}
		if status, body := trade(broker, loser); status != http.StatusServiceUnavailable || body["access_token"] != nil {
			t.Errorf("the trade for %s while Dispatch is away = %d %v, want 503 and no token", privateProject, status, body)
		}
		if status, body := trade(broker, held); status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
			t.Errorf("the trade of %s, whom the backup keeps as held = %d %v, want 400 %s", held.person, status, body, oauthwire.MembershipHeld)
		}
	}

	if status, body := refreshed(t, newLiveBroker(restored[0].Addr, busyKey), busy); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("the refresh of a machine login that was refreshed after the backup = %d %v, want 400 invalid_grant", status, body)
	}
	box := newLiveBroker(restored[0].Addr, quietKey)
	login := func() string {
		t.Helper()
		status, answered := refreshed(t, box, quiet)
		token, _ := answered["access_token"].(string)
		quiet, _ = answered["refresh_token"].(string)
		if status != http.StatusOK || token == "" || quiet == "" {
			t.Fatalf("the refresh of %s's machine login after broker %s = %d %v, want 200 with a token of the login", loser.person, afterRestoreCommand, status, answered)
		}
		return token
	}
	const boxSession = "example-quiet-session"
	withoutDispatch := login()
	if _, answer := box.introspect(t, withoutDispatch, apiToken); answer["active"] != true || answer["person"] != nil || answer["session"] != nil || answer["projects"] != nil {
		t.Errorf("the login's own token while Dispatch is away introspects %v, want it good for no person, no session and no project, as before the restore", answer)
	}
	if status, body := box.exchange(t, machineTrade(withoutDispatch, boxSession, keptProject)); status != http.StatusServiceUnavailable || body["access_token"] != nil {
		t.Errorf("the machine login's trade for %s while Dispatch is away = %d %v, want 503 and no token", keptProject, status, body)
	}
	dispatch.SetDown(false)
	token := login()
	testwait.UntilPolling(t, pathAskEvery, "a token for "+keptProject+" once Dispatch answers again", func() (map[string]any, bool) {
		status, body := box.exchange(t, machineTrade(token, boxSession, keptProject))
		return body, status == http.StatusOK
	})
	if status, body := box.exchange(t, machineTrade(token, boxSession, privateProject)); status != http.StatusBadRequest || body["access_token"] != nil {
		t.Errorf("the machine login's trade for %s, which its person lost = %d %v, want 400 and no token", privateProject, status, body)
	}
}

func refreshed(t *testing.T, box *liveBroker, refresh string) (int, map[string]any) {
	t.Helper()
	return box.post(t, box.dpop, "/v1/oauth/token", url.Values{
		"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID},
	}, "")
}

// addOneOfEachGrant adds what the brokers of this test give nobody: a read token and both grants.
func addOneOfEachGrant(t *testing.T, databaseURL string) {
	t.Helper()
	st, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, statement := range []string{
		`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint)
			values ('example-read', 'example-read', '{}', now() + interval '1 hour', 'example-key')`,
		`insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
			values (gen_random_uuid(), 'example-result', 's', 's', 'p', '{}', '{}', repeat('a', 64), now() + interval '1 hour')`,
		`insert into approve_grants (id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
			select gen_random_uuid(), 'example-approve', id, 's', 's', 'p', '{}', '{}', repeat('a', 64), now() + interval '1 hour' from launcher_credentials limit 1`,
	} {
		if _, err := st.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// restoredGroup is the group a sync told the database before its backup.
const restoredGroup = "team@example.com"

// groupSetOf is how many group lists the database holds, and whether a sync told it the set
// (group_members_head.as_of).
func groupSetOf(t *testing.T, databaseURL string) (lists int, told bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Pool.QueryRow(ctx, `select (select count(*) from group_member_lists),
		(select as_of is not null from group_members_head)`).Scan(&lists, &told); err != nil {
		t.Fatalf("read the group set: %v", err)
	}
	return lists, told
}

// kept counts the answers of Dispatch that a database keeps, and its live tokens and grants.
type kept struct{ full, notHeld, held, projects, rights int }

func keptAnswers(t *testing.T, databaseURL string) kept {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var k kept
	if err := st.Pool.QueryRow(ctx, `select (select count(*) from person_member_kind where member_kind = 'full'),
		(select count(*) from person_standing where not held), (select count(*) from person_standing where held),
		(select count(*) from project_standing),
		(select count(*) from oauth_access_tokens where active) + (select count(*) from oauth_narrowed_access_tokens where active)
			+ (select count(*) from result_grants) + (select count(*) from approve_grants)`).Scan(&k.full, &k.notHeld, &k.held, &k.projects, &k.rights); err != nil {
		t.Fatalf("count what the database keeps: %v", err)
	}
	return k
}

func TestAfterRestoreTakesNoArgumentAndNeedsItsDatabase(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	if out := runWithDatabase(t, binary, storetest.URL(t), 2, afterRestoreCommand, "now"); !strings.Contains(out, "usage: broker "+afterRestoreCommand) {
		t.Errorf("broker %s with an argument printed %q, want its usage", afterRestoreCommand, out)
	}
	if out := runWithDatabase(t, binary, storetest.DatabaseURL(t), exitUnknown, afterRestoreCommand); !strings.Contains(out, "nothing was changed") || strings.Contains(out, "ended:") {
		t.Errorf("broker %s on a database without the broker's tables printed %q, want that nothing was changed", afterRestoreCommand, out)
	}
}
