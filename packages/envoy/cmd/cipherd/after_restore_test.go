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

const afterRestorePrinted = `access tokens ended: 2
read tokens ended: 0
refresh tokens ended: 0
result grants deleted: 0
approve grants deleted: 0
kept answers "full member" deleted: 3
kept answers "not held" deleted: 2
kept answers about projects deleted: 1
`

func TestARestoredBrokerDatabaseGivesNothingBack(t *testing.T) {
	t.Parallel()
	loser := restoredPod{"system:serviceaccount:example-ns:example-loser", "loses@example.com", privateProject, "example-loser-session"}
	limited := restoredPod{"system:serviceaccount:example-ns:example-limited", "limited@example.com", "", "example-limited-session"}
	held := restoredPod{"system:serviceaccount:example-ns:example-held", "held@example.com", privateProject, "example-held-session"}

	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	seen := projectaccesstest.Row{Visibility: "private", Owner: privateOwner, Listed: []string{loser.person, held.person}}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{privateProject: seen},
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
	if status, body := trade(first, held); status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
		t.Fatalf("the trade of %s, whom Dispatch holds = %d %v, want 400 %s", held.person, status, body, oauthwire.MembershipHeld)
	}
	stop(first)
	if standing := keptAnswers(t, liveURL); standing != (kept{full: 3, notHeld: 2, held: 1, projects: 1}) {
		t.Fatalf("the backup keeps the answers %+v, want three full members, one of them held, and one project", standing)
	}
	backedUp, err := url.Parse(liveURL)
	if err != nil {
		t.Fatal(err)
	}
	restoredURL := testdb.DatabaseOn(t, liveURL, strings.TrimPrefix(backedUp.Path, "/"), "broker_restored")

	second := start(liveURL)
	seen.Listed = []string{held.person}
	dispatch.SetRow(privateProject, seen)
	dispatch.SetMemberKind(limited.person, projectaccess.MemberRestricted)
	loss := func(fields map[string]any) map[string]any {
		fields["id"], fields["recorded_at"] = uuid.NewString(), time.Now().UTC().Format(time.RFC3339Nano)
		return fields
	}
	status, answer := newLiveBroker(second.Addr, key).send(t, brokerHTTP, jsonCall(t, "/v1/access-losses", map[string]any{"losses": []map[string]any{
		loss(map[string]any{"person": loser.person, "project": privateProject}),
		loss(map[string]any{"person": limited.person, "limited": true}),
	}}, apiToken))
	if status != http.StatusNoContent {
		t.Fatalf("the note of both losses = %d %s, want 204", status, answer)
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
		t.Errorf("the restored database keeps the answers %+v after broker %s, want only that %s is held", standing, afterRestoreCommand, held.person)
	}

	dispatch.SetDown(true)
	for _, broker := range []*brokerProcess{start(restoredURL), start(restoredURL)} {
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
}

// kept counts the answers of Dispatch that a database keeps.
type kept struct{ full, notHeld, held, projects int }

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
		(select count(*) from project_standing)`).Scan(&k.full, &k.notHeld, &k.held, &k.projects); err != nil {
		t.Fatalf("count the kept answers: %v", err)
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
