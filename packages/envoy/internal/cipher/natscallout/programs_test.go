//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/program"
)

const (
	programCluster      = "https://container.example.com/programs"
	googleIssuer        = "https://accounts.google.com"
	programAccount      = "system:serviceaccount:billing:billing-watch"
	googleProgram       = "billing-watch@example-project.iam.gserviceaccount.com"
	agentAccount        = "system:serviceaccount:example-agents:agent-session"
	googleAgentsAccount = "agent-vm@example-project.iam.gserviceaccount.com"
)

var programOccupant = natslayout.Occupant{Kind: natslayout.KindProgram}

func examplePrograms() *Programs {
	return &Programs{
		GoogleProjects: []string{"example-project"},
		AgentAccounts:  []identity.Account{inCluster(agentAccount), {Kind: google.Kind, Address: googleAgentsAccount}},
	}
}

func signedFor(t testing.TB, issuer, account string) string {
	t.Helper()
	claims := map[string]string{"iss": issuer, "sub": account}
	if strings.Contains(account, "@") {
		claims = map[string]string{"iss": issuer, "sub": "109876543210987654321", "email": account}
	}
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	part := base64.RawURLEncoding.EncodeToString
	return part([]byte(`{"alg":"RS256"}`)) + "." + part(payload) + "." + part([]byte("signature"))
}

func programRequest(token string) Request {
	req := serviceRequest(token)
	req.User, req.ServerTags = natscred.ProgramUser, []string{nativeTag}
	return req
}

func programDeps(caller identity.Caller) Deps {
	return Deps{
		ServiceToken: func(context.Context, string) (identity.Caller, error) { return caller, nil },
		NeedsLayout:  true, programs: examplePrograms(),
	}
}

func TestAProgramSignsInUnderTheNameThatItsOwnTokenGives(t *testing.T) {
	t.Parallel()
	label := newLabel(t, labelKey(1))
	for _, row := range []struct {
		name, issuer, listed string
		account              identity.Account
		pod                  string
		life, lasts          time.Duration
	}{
		{"an account of a cluster", programCluster, "the settings' name of the cluster", inCluster(programAccount), "pod-uid", time.Hour, 10 * time.Minute},
		{"an account of one of our projects", googleIssuer, googleIssuer, identity.Account{Kind: google.Kind, Address: googleProgram}, "", time.Hour, 10 * time.Minute},
		{"a token that ends sooner", programCluster, programCluster, inCluster(programAccount), "pod-uid", 4 * time.Minute, 4 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			token := signedFor(t, row.issuer, row.account.Address)
			req := programRequest(token)
			deps := programDeps(identity.Caller{
				Account: row.account, Issuer: row.listed, Pod: row.pod, IssuedAt: req.Received, Expiry: req.Received.Add(row.life),
			})
			deps.Label = readLabel(label)
			decision, err := Decide(t.Context(), deps, nil, req)
			require.NoError(t, err)

			issuer, account, err := natscred.IssuerAndAccount(token)
			require.NoError(t, err)
			own, err := program.Name(issuer, account)
			require.NoError(t, err)
			rights := program.Rights(own)
			contextID, err := rights.ContextID(own)
			require.NoError(t, err)
			grant, err := natsgrant.Program(own, contextID)
			require.NoError(t, err)
			require.Equal(t, Decision{
				Name: "program/" + own, Grant: grant, Drawn: true, Account: natslayout.ProgramsAccount, Expires: req.Received.Add(row.lasts),
				Labels: []string{label("service", row.account.Address), label("pod", row.pod)}[:labelsOf(row.pod)],
			}, decision)
		})
	}
}

func labelsOf(pod string) int {
	if pod == "" {
		return 1
	}
	return 2
}

func TestWhoeverIsNoProgramOfOursGetsNoProgramsName(t *testing.T) {
	t.Parallel()
	inGoogle := func(address string) identity.Account { return identity.Account{Kind: google.Kind, Address: address} }
	inAWS := func(role string) identity.Account {
		return identity.Account{Kind: aws.Kind, Address: "arn:aws:iam::111122223333:role/" + role}
	}
	none := func(*Deps, *Request) {}
	for _, row := range []struct {
		name    string
		account identity.Account
		edit    func(*Deps, *Request)
		label   string
	}{
		{"the accounts of agents", inCluster(agentAccount), none, "program_not_admitted"},
		{"an agents machine of Google", inGoogle(googleAgentsAccount), none, "program_not_admitted"},
		{"the account that a namespace's pods run as by default", inCluster("system:serviceaccount:billing:default"), none, "program_not_admitted"},
		{"a project of another company", inGoogle("billing-watch@other-project.iam.gserviceaccount.com"), none, "program_not_admitted"},
		{"a project whose name ends as ours does", inGoogle("billing-watch@not-example-project.iam.gserviceaccount.com"), none, "program_not_admitted"},
		{"the default account of a project", inGoogle("123456789012-compute@developer.gserviceaccount.com"), none, "program_not_admitted"},
		{"the address of a person", inGoogle("ada@example.com"), none, "program_not_admitted"},
		{"a role of AWS", inAWS("example-fanout"), none, "program_not_admitted"},
		{"a role of AWS with the name of a program of ours", inAWS(googleProgram), none, "program_not_admitted"},
		{"an account of Google where no project is named", inGoogle(googleProgram), func(deps *Deps, _ *Request) { deps.programs.GoogleProjects = nil }, "program_not_admitted"},
		{"a deployment that lets no program in", inCluster(programAccount), func(deps *Deps, _ *Request) { deps.programs = nil }, "no_credential"},
		{"no token", inCluster(programAccount), func(_ *Deps, req *Request) { req.Password = "" }, "no_credential"},
		{"a token that does not verify", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.ServiceToken = func(context.Context, string) (identity.Caller, error) { return identity.Caller{}, errors.New("no") }
		}, "service_token_not_verified"},
		{"a server of the old set", inCluster(programAccount), func(deps *Deps, req *Request) { deps.NeedsLayout, req.ServerTags = false, []string{firstHoldTag} }, "no_account"},
		{"a server with no step", inCluster(programAccount), func(deps *Deps, req *Request) { deps.NeedsLayout, req.ServerTags = false, nil }, "no_account"},
		{"an ended pod or account", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.Ended = func(context.Context, string, string, time.Time) (bool, error) { return true, nil }
		}, "service_ended"},
		{"an end that nobody can read", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.Ended = func(context.Context, string, string, time.Time) (bool, error) { return false, errors.New("no answer") }
		}, "login_database_unread"},
		{"an account that the sign-in service has ended", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.SignInList = func(_ context.Context, records []signinlist.Record) (signinlist.Standing, error) {
				return signinlist.Standing{Ended: slices.Contains(records, signinlist.Record{Kind: "service", ID: programAccount})}, nil
			}
		}, "signin_ended"},
		{"a list of the sign-in service that nobody can read", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.SignInList = func(context.Context, []signinlist.Record) (signinlist.Standing, error) {
				return signinlist.Standing{}, errors.New("no answer")
			}
		}, "login_database_unread"},
		{"a label key that nobody can read", inCluster(programAccount), func(deps *Deps, _ *Request) {
			deps.Label = func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }
		}, "login_database_unread"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			req := programRequest(signedFor(t, programCluster, row.account.Address))
			deps := programDeps(identity.Caller{Account: row.account, Pod: "pod-uid", IssuedAt: req.Received, Expiry: req.Received.Add(time.Hour)})
			row.edit(&deps, &req)
			decision, err := Decide(t.Context(), deps, nil, req)
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.label, refused.Label, refused.Reason)
			require.Empty(t, decision)
		})
	}
}

func TestAProgramIsRefusedWhereTheLayoutHasNoAccountForIt(t *testing.T) {
	t.Parallel()
	req := programRequest(signedFor(t, programCluster, programAccount))
	deps := programDeps(identity.Caller{Account: inCluster(programAccount), IssuedAt: req.Received, Expiry: req.Received.Add(time.Hour)})
	decision, err := decideProgram(t.Context(), deps, req, natslayout.Layout{Step: natslayout.StepNative, CalloutAccount: "AUTH"})
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "no_account", refused.Label, refused.Reason)
	require.Empty(t, decision)
}

func withReaders(t testing.TB, deps Deps) Deps {
	t.Helper()
	deps.Ended = func(context.Context, string, string, time.Time) (bool, error) { return false, nil }
	deps.Label = readLabel(newLabel(t, labelKey(1)))
	return deps
}

func TestTheServiceStartsWithProgramsOnlyWhereNoAgentCanBeOne(t *testing.T) {
	t.Parallel()
	settings := serviceSettings(t, noHub, testnats.NewCalloutKeys(t))
	settings.Services = []config.NATSService{operatorEntry}
	named := func(accounts ...identity.Account) func(*Programs, *Deps) {
		return func(p *Programs, _ *Deps) { p.AgentAccounts = accounts }
	}
	for _, row := range []struct {
		name string
		edit func(*Programs, *Deps)
		says string
	}{
		{"no account of agents", named(), "no account is named that agents' pods run as"},
		{"an account of no kind", named(inCluster(agentAccount), identity.Account{Address: agentAccount}), `the account "` + agentAccount + `" of kind ""`},
		{"an account of Google as one of a cluster", named(inCluster(googleAgentsAccount)), `the account "` + googleAgentsAccount + `"`},
		{"an account of a cluster as one of Google", named(identity.Account{Kind: google.Kind, Address: agentAccount}), `the account "` + agentAccount + `"`},
		{"an account in another writing", named(inCluster("example-agents/agent-session")), `the account "example-agents/agent-session"`},
		{"the address of a person", named(identity.Account{Kind: google.Kind, Address: "ada@example.com"}), `the account "ada@example.com"`},
		{"the name of a project for its id", func(p *Programs, _ *Deps) { p.GoogleProjects = []string{"example-project", "Example Project"} }, `the Google Cloud project "Example Project"`},
		{"nobody knows which pods have ended", func(_ *Programs, deps *Deps) { deps.Ended = nil }, "which pods have ended"},
		{"nobody has the key of the labels", func(_ *Programs, deps *Deps) { deps.Label = nil }, "the key of the labels"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings, deps := settings, withReaders(t, Deps{})
			settings.Programs = examplePrograms()
			row.edit(settings.Programs, &deps)
			_, err := Start(t.Context(), settings, deps)
			require.ErrorContains(t, err, row.says)
		})
	}
	for _, shared := range []identity.Account{
		inCluster("system:serviceaccount:example-agents:default"), {Kind: google.Kind, Address: "123456789012-compute@developer.gserviceaccount.com"},
	} {
		programs := Programs{AgentAccounts: []identity.Account{shared}}
		require.NoError(t, programs.check(withReaders(t, Deps{})), "agents' pods can run as %s", shared.Address)
	}
}

func TestAProgramThatSignsInAtTheNewServersIsAnsweredByTheReadService(t *testing.T) {
	t.Parallel()
	const readService = "system:serviceaccount:example-ns:example-read-service"
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartConfig(t, testnats.WithCalloutKeys(t, "../../../infra/core/testdata/authorization-native.golden", keys), []string{"-DV", "-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	settings := serviceSettings(t, url, keys)
	var err error
	settings.Services, err = config.ParseNATSServices("catchup-answer/-/*="+readService, boot.Settings{})
	require.NoError(t, err)
	settings.Programs = examplePrograms()
	token, now := signedFor(t, programCluster, programAccount), time.Now()
	startServiceWith(t, settings, withReaders(t, Deps{NeedsLayout: true, ServiceToken: serviceTokens(map[string]platformToken{
		"read-service-token": {account: readService, issued: now, expiry: now.Add(time.Hour)},
		token:                {account: programAccount, issued: now, expiry: now.Add(time.Hour)},
	})}), Decide)

	name, err := program.Name(programCluster, programAccount)
	require.NoError(t, err)
	contextID, err := program.Rights(name).ContextID(name)
	require.NoError(t, err)
	call, err := native.SessionServiceSubject(native.SessionCallVerbList, name, contextID)
	require.NoError(t, err)
	answers, err := native.SessionServiceReplyPrefix(name, contextID)
	require.NoError(t, err)

	reads := connectWith(t, url, nats.UserInfo(natscred.CatchupAnswerUser, "read-service-token"), "")
	_, err = reads.QueueSubscribe(native.CatchupPrefix+native.SessionCallVerbList+".session.*.*", natsgrant.CatchupQueue, func(m *nats.Msg) { _ = m.Respond([]byte("the answer")) })
	require.NoError(t, err)
	require.NoError(t, reads.Flush())
	follows := connectWith(t, url, nats.UserInfo(natscred.ProgramUser, token), answers)
	answer, err := follows.RequestWithContext(testwait.Context(t), call, []byte("{}"))
	require.NoError(t, err)
	require.Equal(t, "the answer", string(answer.Data))

	list, err := server.Connz()
	require.NoError(t, err)
	accounts := map[string]string{}
	for _, conn := range list.Conns {
		accounts[conn.AuthorizedUser] = conn.Account
	}
	require.Equal(t, natslayout.ProgramsAccount, accounts["program/"+name], "the accounts of the connections: %v", accounts)
}
