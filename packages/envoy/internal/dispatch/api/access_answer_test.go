package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestAccessAnswerForServiceIdentities(t *testing.T) {
	t.Parallel()
	world := newRLSWorld(t)
	issuer := newServiceTokenIssuer(t)
	const brokerSubject = "system:serviceaccount:example:broker"
	const listenerSubject = "system:serviceaccount:example:listener"
	const strangerSubject = "system:serviceaccount:example:stranger"
	mint := func(subject string) string {
		return issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	}
	broker, listener, stranger := mint(brokerSubject), mint(listenerSubject), mint(strangerSubject)
	personal := world.personalToken(t, rlsOwner, rlsHush)
	brokerAnswer := serviceOnlyToken(world.caller.jkt)
	brokerAnswer.Service = brokerSubject
	brokered := world.brokerToken(brokerAnswer)
	options := testServerOptions{
		store: world.database, oidc: issuer.verifier(t),
		brokerTokens: func(db *store.Store) *ciphertoken.Verifier { return rlsBrokerVerifier(t, db, world.broker) },
	}
	unconfigured, _, _ := newTestServer(t, options)
	options.accessAccounts = []string{brokerSubject, listenerSubject}
	configured, _, _ := newTestServer(t, options)

	const personPath = "/api/v1/access/person"
	const projectsPath = "/api/v1/access/projects/"
	projectPath := projectsPath + rlsHush
	personQuery := func(person string) string { return "?person=" + url.QueryEscape(person) }
	for _, name := range []string{"broker", "listener"} {
		t.Run(name, func(t *testing.T) {
			token := broker
			if name == "listener" {
				token = listener
			}
			for _, row := range []struct {
				person, kind string
				visible      bool
			}{
				{rlsGrouped, "restricted", true}, {rlsUnlisted, "restricted", false},
				{rlsOwner, "full", true}, {rlsMember, "full", false}, {"missing@example.com", "none", false},
			} {
				res := agentRequest(t, configured, http.MethodGet, projectPath+personQuery(row.person), nil, token)
				requireAccessTokenStatus(t, res, http.StatusOK, "")
				answer := decodeBody[model.AccessAnswer](t, res)
				if answer.Project != rlsHush || answer.Owner != rlsOwner || answer.Person != row.person ||
					answer.Visibility != model.ProjectPrivate || answer.Visible != row.visible || answer.MemberKind != row.kind ||
					answer.SlackChannels == nil || answer.Holder != nil {
					t.Errorf("project answer for %s = %+v (body %s)", row.person, answer, res.Body.String())
				}
				res = agentRequest(t, configured, http.MethodGet, personPath+personQuery(row.person), nil, token)
				requireAccessTokenStatus(t, res, http.StatusOK, "")
				person := decodeBody[model.PersonAnswer](t, res)
				fields := decodeBody[map[string]any](t, res)
				if person.Person != row.person || person.MemberKind != row.kind || person.Held == nil || *person.Held ||
					person.AsOf.IsZero() || len(fields) != 4 {
					t.Errorf("person answer for %s = %s", row.person, res.Body.String())
				}
			}
			res := agentRequest(t, configured, http.MethodGet, projectsPath+rlsMissingProject+personQuery(rlsOwner), nil, token)
			requireAccessTokenStatus(t, res, http.StatusNotFound, "PROJECT_NOT_FOUND")
			res = agentRequest(t, configured, http.MethodGet, personPath, nil, token)
			requireAccessTokenStatus(t, res, http.StatusBadRequest, "INVALID_QUERY")
			res = agentRequest(t, configured, http.MethodGet, projectPath+"?person=", nil, token)
			requireAccessTokenStatus(t, res, http.StatusOK, "")
			if answer := decodeBody[model.AccessAnswer](t, res); answer.Person != "" ||
				answer.MemberKind != model.MemberAnswerNone || answer.Visible || answer.Visibility != model.ProjectPrivate {
				t.Errorf("private project answer for no person = %s", res.Body.String())
			}
		})
	}
	for _, row := range []struct {
		name   string
		bearer string
	}{
		{"broker service account", broker}, {"listener service account", listener}, {"unlisted service account", stranger},
		{"browser", ""}, {"personal token", personal}, {"shared token", "agent-token"}, {"broker-issued token", ""},
	} {
		t.Run("refuse "+row.name, func(t *testing.T) {
			servers := []http.Handler{unconfigured}
			if row.bearer != broker && row.bearer != listener {
				servers = append(servers, configured)
			}
			for _, server := range servers {
				for _, path := range []string{personPath, projectPath} {
					target := path + personQuery(rlsGrouped)
					var res *httptest.ResponseRecorder
					switch row.name {
					case "browser":
						res = dispatchRequest(t, server, http.MethodGet, target, nil, rlsOwner)
					case "broker-issued token":
						res = httptest.NewRecorder()
						server.ServeHTTP(res, world.caller.presenting(t, http.MethodGet, target, brokered, nil))
					default:
						res = agentRequest(t, server, http.MethodGet, target, nil, row.bearer)
					}
					requireAccessTokenStatus(t, res, http.StatusForbidden, apicode.AccessAccountRequired.V1Name())
				}
			}
		})
	}

	t.Run("Cipher client", func(t *testing.T) {
		ln, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(configured)
		if err := server.Listener.Close(); err != nil {
			ln.Close()
			t.Fatal(err)
		}
		server.Listener = ln
		server.Start()
		testcleanup.Add(t, server.Close)
		account := ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN_FILE", accountTokenFile(t, broker))
		client := projectaccess.New(server.URL, account, server.Client())
		project, err := client.Access(t.Context(), rlsHush, rlsGrouped)
		if err != nil || !project.Private() || !project.Visible || !project.SlackChannelsPresent || project.MemberKind != projectaccess.MemberRestricted {
			t.Fatalf("Cipher project answer = %+v, err=%v", project, err)
		}
		if _, err := client.Access(t.Context(), rlsMissingProject, rlsGrouped); !errors.Is(err, projectaccess.ErrProjectNotFound) {
			t.Fatalf("Cipher missing project: %v, want ErrProjectNotFound", err)
		}
		person, err := client.Person(t.Context(), rlsGrouped)
		if err != nil || person.Held || person.AsOf.IsZero() || person.MemberKind != projectaccess.MemberRestricted {
			t.Fatalf("Cipher person answer = %+v, err=%v", person, err)
		}
		states, err := client.States(t.Context(), []string{rlsHush, rlsOpen, rlsMissingProject})
		if err != nil || !states[rlsHush].Private() || states[rlsHush].Visible ||
			!states[rlsOpen].Public() || !states[rlsOpen].Visible || !states[rlsMissingProject].Missing ||
			states[rlsOpen].MemberKind != projectaccess.MemberNone || states[rlsHush].MemberKind != projectaccess.MemberNone {
			t.Fatalf("Cipher project states = %+v, err=%v", states, err)
		}
	})
}
