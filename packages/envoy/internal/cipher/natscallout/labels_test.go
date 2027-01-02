//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslevel"
)

func labelKey(first byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = first + byte(i)
	}
	return key
}

func readLabel(label func(kind, id string) string) func() (func(kind, id string) string, ReadResult) {
	return func() (func(kind, id string) string, ReadResult) { return label, ReadOK }
}

func newLabel(t testing.TB, key []byte) func(kind, id string) string {
	t.Helper()
	label, err := NewLabel(key)
	require.NoError(t, err)
	return label
}

// Each want is the output of Python's hmac over the key, the kind, a zero byte and the id.
func TestALabelIsAKeyedHashOfItsKindAndID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		key      byte
		kind, id string
		want     string
	}{
		{"a person", 0, "person", "Ada.Example@example.com", "envoy-person:194296d4135f8c2089d1a7c26563a026"},
		{"the same person in lower case", 0, "person", "ada.example@example.com", "envoy-person:b62f70fc9d09f3d1323342b79524cb85"},
		{"the first person in another database", 1, "person", "Ada.Example@example.com", "envoy-person:88719cac4f0a3f60321ecde8c775ab19"},
		{"a service", 0, "service", "system:serviceaccount:example-ns:Example", "envoy-service:4f966f3777fe7416333bdf477565dbeb"},
		{"a path", 0, "path", strings.Repeat("0123456789abcdef", 4), "envoy-path:c5fdbc94b3967bd115bfaba66fc46958"},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.want, newLabel(t, labelKey(row.key))(row.kind, row.id))
		})
	}
}

func TestTwoPairsOfAKindAndAnIDShareNoHash(t *testing.T) {
	t.Parallel()
	label := newLabel(t, labelKey(0))
	hash := func(kind, id string) string {
		_, digits, _ := strings.Cut(label(kind, id), ":")
		return digits
	}
	require.NotEqual(t, hash("pod", "x-1"), hash("podx", "-1"), "the kind and the id run into each other")
	require.NotEqual(t, hash("token", "id-1"), hash("credential", "id-1"), "two kinds of one id share a hash")
}

func TestALabelNeedsTheWholeKey(t *testing.T) {
	t.Parallel()
	for _, bytes := range []int{0, 31, 33} {
		_, err := NewLabel(make([]byte, bytes))
		require.Error(t, err, "a key of %d bytes was taken", bytes)
	}
}

func hubConnections(t *testing.T, server *testnats.Server) []*natsserver.ConnInfo {
	t.Helper()
	resp, err := http.Get(server.MonitorURL() + "/connz?auth=true&limit=1024")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the hub's /connz")
	var list natsserver.Connz
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&list))
	require.Equal(t, list.Total, len(list.Conns), "the hub's list is one of several pages")
	return list.Conns
}

func labelled(list []*natsserver.ConnInfo, label string) []uint64 {
	var found []uint64
	for _, connection := range list {
		if connection.Tags.Contains(label) {
			found = append(found, connection.Cid)
		}
	}
	return found
}

type labelledRight struct {
	name    string
	connect func(t *testing.T, url string) (*nats.Conn, error)
	records [][2]string
}

func signInOf(t testing.TB, id string, edit func(answer *oauthwire.Introspection)) *session {
	t.Helper()
	s := newSession(t, id, 15*time.Minute)
	s.answer.Records.Request = "Request-of-" + id
	edit(&s.answer)
	return s
}

func linkOf(session string) string {
	return strings.Repeat("0", 64-len(session)) + session
}

func signInsOfEachKind(t testing.TB) (map[string]*session, []labelledRight) {
	t.Helper()
	const person = "some.person@example.com"
	sessions := map[string]*session{}
	var rights []labelledRight
	for _, row := range []struct {
		name    string
		edit    func(answer *oauthwire.Introspection)
		records [][2]string
	}{
		{"a machine login", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Records.Credential = "Some.Person@example.com", "Machine-Login-1"
		}, [][2]string{{"credential", "Machine-Login-1"}, {"person", person}}},
		{"a Dispatch sign-in", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Records.Credential = "some.person@Example.com", "dispatch-sign-in-1"
		}, [][2]string{{"credential", "dispatch-sign-in-1"}, {"person", person}}},
		{"a Google machine", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Service = "", "Example-Fleet"
			answer.Records.Credential = "google-machine-1"
			answer.Records.Account, answer.Records.Issued = "vm@example-project.iam.gserviceaccount.com", 1
		}, [][2]string{{"credential", "google-machine-1"}, {"service", "Example-Fleet"}, {"service", "vm@example-project.iam.gserviceaccount.com"}}},
		{"a person on a machine", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Machine = "other.person@example.com", "vm@example-project.iam.gserviceaccount.com"
			answer.Records.Credential, answer.Records.SignIn = "google-machine-2", "Sign-In-Row-1"
		}, [][2]string{{"credential", "google-machine-2"}, {"signin", "Sign-In-Row-1"}, {"person", "other.person@example.com"}}},
		{"a pod with a registered session", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Records.Registration = "pod.person@example.com", `["pod","0f7c1c0e-POD","Example-Session"]`
			answer.Records.Pod = "0f7c1c0e-POD"
		}, [][2]string{{"registration", `["pod","0f7c1c0e-POD","Example-Session"]`}, {"person", "pod.person@example.com"}, {"pod", "0f7c1c0e-POD"}}},
		{"a pane", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Records.Registration = "pane.person@example.com", `["pane","Example-Machine","Example-Pane"]`
		}, [][2]string{{"registration", `["pane","Example-Machine","Example-Pane"]`}, {"person", "pane.person@example.com"}}},
		{"a workflow", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Service = "", "example/repo/.github/workflows/Build.yaml@refs/heads/main"
			answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{"ACME"}
		}, [][2]string{{"service", "example/repo/.github/workflows/Build.yaml@refs/heads/main"}}},
	} {
		id := "ses_" + strings.ReplaceAll(strings.ToLower(row.name), " ", "_")
		s := signInOf(t, id, row.edit)
		sessions[row.name] = s
		rights = append(rights, labelledRight{
			name:    row.name,
			connect: func(t *testing.T, url string) (*nats.Conn, error) { return connectSession(t, url, s, nil) },
			records: append(row.records, [2]string{"token", "Request-of-" + id}, [2]string{"path", linkOf(id)}),
		})
	}
	return sessions, rights
}

func servicesOfEachKind(t *testing.T) ([]config.NATSService, map[string]identity.Caller, []labelledRight) {
	t.Helper()
	now := time.Now()
	var entries []config.NATSService
	callers := map[string]identity.Caller{}
	var rights []labelledRight
	for _, kind := range config.NATSServiceKinds() {
		entry := config.NATSService{
			Kind: kind, MachineID: "example-machine", AllProjects: true,
			Account: inCluster("system:serviceaccount:example-ns:Example-" + string(kind)),
		}
		if kind == config.NATSEdgeListener || kind == config.NATSProofFrontier {
			entry.AllProjects, entry.Projects = false, []string{"PRIV"}
		}
		raw, pod := "token-of-"+string(kind), "Pod-Uid-of-"+string(kind)
		records := [][2]string{{"service", entry.Account.Address}, {"pod", pod}}
		if kind == config.NATSMeasure {
			entry.Account, pod = identity.Account{Kind: google.Kind, Address: measureAccount}, ""
			records = [][2]string{{"service", measureAccount}}
		}
		entries = append(entries, entry)
		callers[raw] = identity.Caller{Account: entry.Account, Pod: pod, IssuedAt: now, Expiry: now.Add(time.Hour)}
		rights = append(rights, labelledRight{"the service " + string(kind), connectingAs(entry.User(), raw), records})
	}
	return entries, callers, rights
}

func connectingAs(user, password string) func(t *testing.T, url string) (*nats.Conn, error) {
	return func(t *testing.T, url string) (*nats.Conn, error) {
		nc, err := nats.Connect(url, nats.UserInfo(user, password), nats.Timeout(10*time.Second), nats.NoReconnect())
		if err == nil {
			t.Cleanup(nc.Close)
		}
		return nc, err
	}
}

func TestEachConnectionIsFoundByTheRecordsBehindItsRight(t *testing.T) {
	t.Parallel()
	sessions, rights := signInsOfEachKind(t)
	entries, callers, services := servicesOfEachKind(t)
	rights = append(rights, services...)
	issuer, issuerPublic := newIssuer(t)
	reader, _ := clickHouseJWT(t, issuer, time.Now(), time.Now().Add(time.Hour))
	rights = append(rights, labelledRight{"ClickHouse's reader", connectingAs(natscred.ClickHouseUser, reader), [][2]string{{"service", "clickhouse"}}})

	var known []*session
	for _, s := range sessions {
		known = append(known, s)
	}
	label := newLabel(t, labelKey(0))
	deps := Deps{
		Introspect: introspector(known...),
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			return callers[raw], nil
		},
		Paths: func(_ context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return sessionpath.Admission{Path: sessionpath.Legacy, Link: linkOf(login.Session)}, nil, nil
		},
		Label:            readLabel(label),
		ClickHouseIssuer: issuerPublic,
	}
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	settings := serviceSettings(t, url, keys)
	settings.Services = entries
	startServiceWith(t, settings, deps, Decide)

	holders := map[string][]uint64{}
	carried := map[uint64][]string{}
	for _, right := range rights {
		nc, err := right.connect(t, url)
		require.NoError(t, err, "the hub refused %s", right.name)
		cid, err := nc.GetClientID()
		require.NoError(t, err)
		for _, record := range right.records {
			require.True(t, IsLabelKind(record[0]), "a connection of %s carries a label of the kind %q, which IsLabelKind does not know", right.name, record[0])
			want := label(record[0], record[1])
			holders[want] = append(holders[want], cid)
			carried[cid] = append(carried[cid], want)
		}
	}
	list := hubConnections(t, server)
	for want, cids := range holders {
		require.ElementsMatch(t, cids, labelled(list, want), "the connections that the hub lists under %s", want)
	}
	listed := 0
	for _, connection := range list {
		want, admitted := carried[connection.Cid]
		if !admitted {
			require.Empty(t, connection.Tags, "a connection that the auth service did not admit carries labels")
			continue
		}
		listed++
		require.ElementsMatch(t, append(want, natslevel.Tag(natslevel.Newest())), []string(connection.Tags), "the login level and the labels of %s", connection.AuthorizedUser)
	}
	require.Equal(t, len(rights), listed, "the hub does not list each connection")
	require.Len(t, holders[label("person", "some.person@example.com")], 2, "one person's two connections do not share the person's label")
	require.Empty(t, labelled(list, label("person", "Some.Person@example.com")), "the label was made from the address as a sign-in spells it")
	require.Empty(t, labelled(list, label("credential", "machine-login-1")), "the label was made from the id in lower case")
}

func TestAMachinesConnectionNamesThePersonBehindIt(t *testing.T) {
	t.Parallel()
	const person = "some.person@example.com"
	label := newLabel(t, labelKey(0))
	for _, row := range []struct {
		name            string
		person, service string
		behind          string
		want            []string
	}{
		{"a machine's session held for a person", "", "example-fleet", "Some.Person@example.com", []string{label("service", "example-fleet"), label("person", person)}},
		{"a machine's session held for nobody", "", "example-fleet", "", []string{label("service", "example-fleet")}},
		{"a person's own session", person, "", person, []string{label("person", person)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := signInOf(t, "ses_a", func(answer *oauthwire.Introspection) {
				answer.Person, answer.Service, answer.HoldPerson = row.person, row.service, row.behind
			})
			admitted, err := Decide(t.Context(), Deps{Introspect: introspector(s), Label: readLabel(label)}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			require.ElementsMatch(t, append(row.want, label("token", "Request-of-ses_a")), admitted.Labels)
		})
	}
}

func TestAPersonHasAnotherLabelInAnotherDatabase(t *testing.T) {
	t.Parallel()
	const person = "some.person@example.com"
	tags := make([][]string, 2)
	for i := range tags {
		s := signInOf(t, "ses_a", func(answer *oauthwire.Introspection) { answer.Person = person })
		keys := testnats.NewCalloutKeys(t)
		server, url := testnats.StartWithCalloutServer(t, keys)
		startService(t, url, keys, Deps{Introspect: introspector(s), Label: readLabel(newLabel(t, labelKey(byte(i))))}, Decide)
		nc, err := connectSession(t, url, s, nil)
		require.NoError(t, err)
		cid, err := nc.GetClientID()
		require.NoError(t, err)
		for _, connection := range hubConnections(t, server) {
			if connection.Cid == cid {
				tags[i] = connection.Tags
			}
		}
		require.Contains(t, tags[i], newLabel(t, labelKey(byte(i)))("person", person))
	}
	for _, tag := range tags[0] {
		if tag == natslevel.Tag(natslevel.Newest()) {
			continue
		}
		require.NotContains(t, tags[1], tag, "a label of one database is one of the other's too")
	}
}

func TestAPathsLabelIsNewAfterAMoveThereAndBack(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_a", 15*time.Minute)
	link := linkOf("first")
	label := newLabel(t, labelKey(0))
	deps := Deps{
		Introspect: introspector(s),
		Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return sessionpath.Admission{Path: sessionpath.Legacy, Link: link}, nil, nil
		},
		Label: readLabel(label),
	}
	before, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
	require.NoError(t, err)
	link = linkOf("after-the-move-back")
	after, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
	require.NoError(t, err)
	require.Contains(t, before.Labels, label("path", linkOf("first")))
	require.Contains(t, after.Labels, label("path", linkOf("after-the-move-back")))
	require.NotContains(t, after.Labels, label("path", linkOf("first")))
}

func TestAUserCarriesTheLoginLevelAloneWithoutALabel(t *testing.T) {
	t.Parallel()
	now := time.Now()
	s := signInOf(t, "ses_a", func(*oauthwire.Introspection) {})
	req := s.request(t, "nonce")
	decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, req)
	require.NoError(t, err)
	require.Nil(t, decision.Labels)
	user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), req, decision, nil, now, nil)
	require.Nil(t, refused)
	require.Equal(t, jwt.TagList{natslevel.Tag(natslevel.Newest())}, user.Tags)
}
