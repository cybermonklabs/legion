//go:build unix

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	lookSession      = "envoy-login-look"
	brokersPublicURL = "https://broker.example"
)

// innerAddress sends each request to the broker's address inside the cluster, whatever address the client signed for.
type innerAddress string

func (address innerAddress) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.URL.Scheme, request.URL.Host, request.Host = "http", string(address), ""
	return http.DefaultTransport.RoundTrip(request)
}

// The broker holds each proof against its public address, and the program calls it at another one.
func TestTheTestSessionGetsItsToken(t *testing.T) {
	t.Parallel()
	s := newPathStandWithDeployedTimes(t)
	settings := []string{
		offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + storetest.DatabaseURL(t), "BROKER_PUBLIC_URL=" + brokersPublicURL,
		"BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount, "BROKER_EXCHANGE_JOB_ACCOUNTS=" + judgeAccount + "=" + oauthwire.ProjectScopePublic + "=" + lookSession,
	}
	s.start(t, settings)
	login, deps := s.loginBeside(t, settings)
	subject := writeTempFile(t, "exchange-token", []byte(mintPodToken(t, s.cluster, s.key, judgeAccount, exchangeAudience, "envoy-login-0")))
	trades := func(brokerURL string) *cipherclient.Client {
		client, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(brokerURL), Key: proofKey(t), Subject: cipherclient.NewProjectedToken(subject), Session: lookSession,
			Paths: []string{"legacy", "native"}, HTTP: &http.Client{Transport: innerAddress(s.brokers[0].Addr)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}

	if _, err := trades("http://" + s.brokers[0].Addr).Token(t.Context()); err == nil {
		t.Error("the broker takes a proof for the address inside the cluster, want one for its public address alone")
	}
	client := trades(brokersPublicURL)
	if token, err := client.Token(t.Context()); err != nil || token.Path != "native" || token.PathProblem != "" {
		t.Fatalf("the trade answers %+v (%v), want a token that names the path native", token, err)
	}
	decision, err := natscallout.Decide(t.Context(), deps, login.NATS.Services, signInRequest(t, client))
	if err != nil {
		t.Fatalf("the login refuses the test session: %v", err)
	}
	if decision.Path != sessionpath.Native {
		t.Errorf("the login lets the test session in on the path %q, want native", decision.Path)
	}
}

// loginBeside is the login of a program beside the stand's broker, in this process, with what it decides by.
func (s *pathStand) loginBeside(t *testing.T, settings []string) (config.NATSLogin, natscallout.Deps) {
	t.Helper()
	given := map[string]string{}
	for _, setting := range slices.Concat(s.env, settings) {
		name, value, _ := strings.Cut(setting, "=")
		given[name] = value
	}
	read, err := config.LoadNATSLogin(func(name string) string { return given[name] })
	if err != nil {
		t.Fatal(err)
	}
	login, err := natslogin.OpenToAnswer(t.Context(), natslogin.Options{NATS: read.NATS, Registry: metrics.New(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	identities, err := identityboot.Open(t.Context(), read.Identity, identityboot.KeysOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	account := ciphertoken.NewAccountToken("the login's token", writeTempFile(t, "cipher-token", []byte(accountToken(t, s.cluster, s.key, judgeAccount))))
	reader, err := ciphertoken.NewLoginReader("http://"+s.brokers[0].Addr, account, nil, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	return read, login.Deps(identities, func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, _, err := reader.Read(ctx, token)
		return answer, err
	})
}

// signInRequest is the hub's question about a connection of client's session, signed as natscred signs one.
func signInRequest(t *testing.T, client *cipherclient.Client) natscallout.Request {
	t.Helper()
	var options nats.Options
	option, _ := natscred.Session(client)
	if err := option(&options); err != nil {
		t.Fatal(err)
	}
	request := natscallout.Request{Received: time.Now(), Nonce: rand.Text()}
	signature, err := options.SignatureCB([]byte(request.Nonce))
	if err != nil {
		t.Fatal(err)
	}
	request.Sig, request.Token = base64.RawURLEncoding.EncodeToString(signature), options.TokenHandler()
	return request
}

// ownSession is a session with a pod, an account and a person of its own.
type ownSession struct{ name, project string }

func (o ownSession) account() string { return "system:serviceaccount:example-ns:example-" + o.name }
func (o ownSession) person() string  { return o.name + "@example.com" }

func exchangeAccounts(sessions ...ownSession) string {
	entries := []string{podAccount + "=" + project + "=" + person}
	for _, own := range sessions {
		entries = append(entries, own.account()+"="+own.project+"="+own.person())
	}
	return "BROKER_EXCHANGE_ACCOUNTS=" + strings.Join(entries, " ")
}

// The two programs answer one after the other at one hub, and each connects everybody to the same: the label of each
// refusal, the account and the rights of each connection, and its labels.
func TestTheProgramAnswersAsCipherDoes(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	ofEndedPod, ofHeld, withTwoLists := ownSession{"ended-pod", project}, ownSession{"held", project}, ownSession{"two-lists", project}
	whileDispatchHangs, member, outsider := ownSession{"patient", project}, ownSession{"member", privateProject}, ownSession{"outsider", privateProject}
	sessions := []ownSession{ofEndedPod, ofHeld, withTwoLists, whileDispatchHangs, member, outsider}
	kinds, registrars := map[string]string{person: projectaccess.MemberFull}, []string{registrarAccount + "=" + podAccount}
	for _, own := range sessions {
		kinds[own.person()] = projectaccess.MemberFull
		registrars = append(registrars, registrarAccount+"="+own.account())
	}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		project: {Visibility: "public"}, otherProject: {Visibility: "public"},
		privateProject: {Visibility: "private", Owner: privateOwner, Listed: []string{member.person()}},
	}, kinds)
	google, github := oidctest.New(t), oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	github.PublishKey(t, "github-key")
	s.env = append(s.env, googleExchangeEnv(t, s.databaseURL, s.cluster, github, google, longAccessSeconds)...)
	s.share(exchangeAccounts(sessions...), "BROKER_POD_REGISTRARS="+strings.Join(registrars, " "), "BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n")))
	s.startBroker(t)

	attempts, refusals := s.everySignIn(t), map[string]string{}
	first := func(own ownSession) (pathSession, hubSignIn) {
		p := s.sessionOf(t, own.account(), "ses_"+own.name)
		signIn := s.sessionWith(p, p.tokenOn(t, "native"))
		s.try(t, p.name, true, signIn)
		return p, signIn
	}
	refused := func(who, label string, signIn hubSignIn) {
		attempts, refusals[who] = append(attempts, attempt{who, false, signIn}), label
	}
	endedPod, signIn := first(ofEndedPod)
	refused("a session whose pod has ended", "service_ended", signIn)
	_, signIn = first(ofHeld)
	refused("a session whose person Dispatch holds", "membership_held", signIn)
	_, signIn = first(member)
	attempts = append(attempts, attempt{"a member of a private project", true, signIn})
	_, patient := first(whileDispatchHangs)

	ofFleet, token := s.sessionBy(t, "ses_of_ended_account", s.fleetFormOf(t, google, googleKey))
	signIn = s.sessionWith(ofFleet, token)
	s.try(t, ofFleet.name, true, signIn)
	refused("a session whose account has ended", "service_ended", signIn)

	listed, signIn := first(withTwoLists)
	stays, err := signIn(s.servers.Servers[0].URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stays.Close)
	other := s.brokerWithoutAHub(t, exchangeAccounts(ownSession{withTwoLists.name, otherProject}))
	refused("a session with another list of projects", "path_another_list", s.sessionWith(listed, listed.tokenWithAnotherList(t, other, sessionlist.DiffersInProjects)))

	if _, err := connectTo(t, s.loginURL).Exec(t.Context(), `insert into nats_ended (kind, record, ended_at, reason, ended_by)
		values ('pod', $1, now(), 'example', 'example'), ('service', $2, now(), 'example', 'example')`, "pod-of-"+endedPod.name, poolFleetAccount); err != nil {
		t.Fatal(err)
	}
	dispatch.SetHeld(ofHeld.person(), true)
	stranger := s.sessionOf(t, outsider.account(), "ses_"+outsider.name)

	// answers has one program answer each sign-in, and is its lines of them in order.
	answers := func(program *brokerProcess) []signinlog.Line {
		if status, answer := newLiveBroker(s.brokers[0].Addr, stranger.proof).exchange(t, stranger.form(t)); status != http.StatusBadRequest || answer["access_token"] != nil {
			t.Errorf("the trade of a stranger for a private project = %d with a token %t, want 400 and none", status, answer["access_token"] != nil)
		}
		began := time.Now()
		s.tries = 0
		dispatch.SetStall(time.Minute)
		s.try(t, "a session whose person was read before", true, patient)
		if took := time.Since(began); took > 1500*time.Millisecond {
			t.Errorf("a session whose person was read before got in after %s while Dispatch does not answer, want 1.5s at most", took)
		}
		dispatch.SetStall(0)
		s.tryAll(t, attempts)
		return testwait.Until(t, "a line of each sign-in", func() ([]signinlog.Line, bool) {
			lines := slices.DeleteFunc(linesOf(t, program), func(line signinlog.Line) bool { return line.At < began.UnixMilli() })
			slices.SortStableFunc(lines, func(a, b signinlog.Line) int { return int(a.At - b.At) })
			return lines, len(lines) == s.tries
		})
	}
	s.startBroker(t)
	brokers := answers(s.brokers[0])
	s.withoutTheBrokersPart(t)
	program := s.startCopy(t)
	s.awaitCuts(t, program)
	programs := answers(program.brokerProcess)

	who := []string{"a session whose person was read before"}
	for _, made := range attempts {
		who = append(who, made.who)
	}
	for i, line := range brokers {
		pair := judged{broker: line, judge: programs[i]}
		pair.judge.Connection = line.Connection
		if pair.differ() {
			t.Errorf("the two answer %s differently:\n%+v\n%+v", who[i], pair.broker, pair.judge)
		}
		if want := refusals[who[i]]; want != "" && line.Answer != want {
			t.Errorf("the broker refuses %s as %s, want %s", who[i], line.Answer, want)
		}
	}
	requireRunning(t, stays, listed.name)
}

// fleetFormOf is the trade of a machine that signs in with a Google account of its own.
func (s *answerStand) fleetFormOf(t *testing.T, google *oidctest.Issuer, key *oidctest.Key) url.Values {
	t.Helper()
	claims := google.Claims(poolFleetAccount, machineAudience)
	claims["email"], claims["email_verified"] = poolFleetAccount, true
	claims["iat"], claims["exp"] = time.Now().Unix(), time.Now().Add(time.Hour).Unix()
	return machineForm(google.Mint(t, key, claims), "ses_of_ended_account")
}

func TestAWrongCopyNeverJoins(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.startBroker(t)
	others := testnats.NewCalloutKeys(t)
	seeds := seedSettings(t, others)
	copies := map[string][]*loginCopy{}
	for _, wrong := range []struct {
		look, setting string
	}{
		{"keys", seeds["BROKER_NATS_XKEY_SEED_FILE"]},
		{"keys", seeds["BROKER_NATS_ISSUER_SEED_FILE"]},
		{"database", config.NATSLoginDatabaseVariable + "=" + s.anotherDatabase(t)},
		{"database", "ENVOY_LOGIN_CIPHER_URL=http://" + reservedAddress(t)},
		{"sign-in", config.NATSLoginDatabaseVariable + "=" + onlyReading(t, s.loginURL)},
	} {
		copies[wrong.look] = append(copies[wrong.look], s.startCopy(t, wrong.setting))
	}
	unknown := s.startCopy(t, seeds["BROKER_NATS_SEED_FILE"],
		fmt.Sprintf("ENVOY_LOGIN_HUB_KEYS=user=%s,issuer=%s,xkey=%s", others.ServicePublic, s.keys.IssuerPublic, s.keys.XKeyPublic))

	service := s.service(t)
	everybodyGetsIn := func() {
		t.Helper()
		s.try(t, "a service beside copies that may not join", true, service)
	}
	everybodyGetsIn()
	for look, wrong := range copies {
		for _, c := range wrong {
			c.requireOut(t, look)
			everybodyGetsIn()
		}
	}
	unknown.awaitSeries(t, "the hub to refuse a copy that it does not know", "broker_nats_callout_login_refused", "")
	everybodyGetsIn()
	unknown.requireAnsweredNobody(t)
}

// anotherDatabase is a database with the login's tables that the broker does not use.
func (s *answerStand) anotherDatabase(t *testing.T) string {
	t.Helper()
	address := storetest.DatabaseURL(t)
	command := s.envoyLogin(t, config.NATSLoginDatabaseVariable+"="+address)
	command.Args = append(command.Args, "migrate")
	if said, err := command.CombinedOutput(); err != nil {
		t.Fatalf("envoy-login migrate: %v\n%s", err, said)
	}
	return address
}

func onlyReading(t *testing.T, databaseURL string) string {
	t.Helper()
	address, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	query := address.Query()
	query.Set("default_transaction_read_only", "on")
	address.RawQuery = query.Encode()
	return address.String()
}

func TestACopyThatReachesTwoOfThreeServers(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.startBroker(t)
	c := s.startCopy(t, "BROKER_NATS_URLS="+strings.Join([]string{s.servers.Servers[0].URL(), s.servers.Servers[1].URL(), "nats://" + reservedAddress(t)}, ","))
	c.awaitAnswering(t)
	service := s.service(t)
	for _, server := range s.servers.Servers {
		s.awaitLinesOf(t, server.URL(), service, s.brokers[0], c.brokerProcess)
	}
	if status := c.ready(t); status != http.StatusOK {
		t.Errorf("/readyz of a copy that reaches two of three servers answers %d, want 200", status)
	}
}

func TestTheProgramCuts(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.startBroker(t)
	s.awaitCuts(t, s.startCopy(t))
	p := s.session(t, "ses_cut")
	token := p.tokenOn(t, "native")
	conn, err := s.sessionWith(p, token)(s.servers.Servers[0].URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	var record string
	_, signature, _ := strings.Cut(token, ".")
	if err := connectTo(t, s.databaseURL).QueryRow(t.Context(), `select request_id from oauth_access_tokens where signature = $1`, signature).Scan(&record); err != nil {
		t.Fatal(err)
	}
	login := connectTo(t, s.loginURL)
	freeze(t, s.brokers[0])
	ended := time.Now()
	if _, err := login.Exec(t.Context(), `insert into nats_cuts (kind, record, cause) values ('token', $1, 'token_revoked')`, record); err != nil {
		t.Fatal(err)
	}
	requireCutInTime(t, conn, ended, p.name)
}

func TestAPodEndedWhileBothAnswerStaysOut(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.startBroker(t)
	c := s.startCopy(t)
	c.awaitAnswering(t)
	pod := uuid.NewString()
	fresh := func() hubSignIn {
		claims := s.cluster.Claims(programAccount(config.NATSDaemon), pathHubAudience)
		claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
		return s.withToken(natscred.ServiceUser, s.kept(s.cluster.Mint(t, s.key, claims)))
	}
	s.awaitLinesOf(t, s.servers.Servers[0].URL(), fresh(), s.brokers[0], c.brokerProcess)
	if status, answer, _ := s.endPod(t, pod); status != http.StatusOK {
		t.Fatalf("the end of the pod = %d %v, want 200", status, answer)
	}
	outAtEach := func(when string) {
		t.Helper()
		for range s.servers.Servers {
			s.try(t, "a pod that has ended, "+when, false, fresh())
		}
	}
	outAtEach("while both answer")
	outAtEach("while both answer")
	c.Terminate(t)
	c.WaitExit(t, "its stop")
	outAtEach("once the broker answers alone")
}

func TestBothSetsGoOnWhileOneIsAway(t *testing.T) {
	t.Parallel()
	sets := newSetsStand(t)
	sets.native.start(t)
	s := answersBeside(t, newLoginBeside(t, sets.pathStand, sets.onBothSets()...))
	s.start(t, s.settings)
	s.reach(s.brokers[0])
	c := s.startCopy(t, "ENVOY_LOGIN_WITHOUT_CUT=true")
	programs := []*brokerProcess{s.brokers[0], c.brokerProcess}
	for _, program := range programs {
		program.AwaitRecord(t, loginAnswers, map[string]any{"servers": sets.hub})
		program.AwaitRecord(t, loginAnswers, map[string]any{"hub": "native"})
	}
	service := s.program(t, natscred.ServiceUser, programAccount(config.NATSDispatch))
	accounts := map[letsIn]string{}
	for _, at := range []letsIn{sets.todays(), sets.newServers()} {
		s.awaitLinesOf(t, at.url, func(url string) (*nats.Conn, error) {
			conn, err := service(url)
			if err != nil {
				return nil, err
			}
			account := sets.accountAt(t, at, conn)
			if accounts[at] != "" && accounts[at] != account {
				conn.Close()
				return nil, fmt.Errorf("it stands in the account %s and stood in %s", account, accounts[at])
			}
			accounts[at] = account
			return conn, nil
		}, programs...)
	}
	if today, native := accounts[sets.todays()], accounts[sets.newServers()]; today == native || native != dispatcher.account {
		t.Errorf("the service stands in %s at today's servers and in %s at the new ones, want %s there and another one at today's", today, native, dispatcher.account)
	}
	sets.native.stop(t)
	s.awaitLinesOf(t, sets.hub, service, programs...)
	sets.native.start(t)
	sets.awaitIn(t, sets.native.url(), dispatcher)
	sets.server.Stop(t)
	s.awaitLinesOf(t, sets.native.url(), service, programs...)
}

func TestTheBrokersNotesSayWhereItStands(t *testing.T) {
	t.Parallel()
	sets := newSetsStand(t)
	sets.native.start(t)
	loginURL := storetest.DatabaseURL(t)
	settings := append(sets.onBothSets(), offersNative, config.NATSLoginDatabaseVariable+"="+loginURL, "BROKER_NATS_LOGIN_ACCOUNT="+judgeAccount)
	alone := sets.startWithoutAHub(t, offersNative, namesPrograms, config.NATSLoginDatabaseVariable+"="+loginURL, "BROKER_NATS_LOGIN_ACCOUNT="+judgeAccount)
	alone.AwaitRecord(t, "the NATS login's database", nil)
	login := connectTo(t, loginURL)
	// keeps waits until the notes that the brokers write again, once all are deleted, are want.
	keeps := func(when string, want ...string) {
		t.Helper()
		testwait.Until(t, "the notes "+when, func() ([]string, bool) {
			if _, err := login.Exec(t.Context(), `delete from nats_cut_looks where part like 'login-%'`); err != nil {
				t.Fatal(err)
			}
			testwait.Pause(natslogin.NoteEvery + time.Second)
			found, err := login.Query(t.Context(), `select part from nats_cut_looks where part like 'login-%' order by part`)
			if err != nil {
				t.Fatal(err)
			}
			notes, err := pgx.CollectRows(found, pgx.RowTo[string])
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return notes, slices.Equal(notes, want)
		})
	}
	keeps("of a broker without a hub")
	stopBroker(t, alone)
	sets.begin(t, settings...)
	keeps("of a broker that answers both sets", "login-cipher", "login-cipher-at-new-hub")
	sets.native.stop(t)
	keeps("once the new servers are away", "login-cipher")
	sets.server.Stop(t)
	keeps("once the hub is away", "login-cipher")
}
