//go:build natslive

package gcp_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func authConfOf(t *testing.T, args *gcp.ClusteredNatsHubArgs) string {
	t.Helper()
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	return s.AuthConf
}

func TestClusteredNatsHubReloadRefusesACalloutChange(t *testing.T) {
	t.Parallel()
	without := withoutTailnet(clusteredArgs())
	without.Users = append(without.Users, authServiceUser())
	with := calloutClusteredHub()
	server, _ := testnats.StartConfig(t, authConfOf(t, without), nil, true)

	t.Run("a users change without a callout reloads", func(t *testing.T) {
		changed := withoutTailnet(clusteredArgs())
		changed.Users = append(changed.Users, authServiceUser())
		changed.Users[1].Permissions.Publish.Allow = []string{"notifications.>"}
		require.NoError(t, server.Reload(t, authConfOf(t, changed)))
	})
	t.Run("adding the callout is refused", func(t *testing.T) {
		err := server.Reload(t, authConfOf(t, with))
		require.ErrorContains(t, err, "config reload not supported for AuthCallout")
	})
	t.Run("on a server that started with the callout", func(t *testing.T) {
		server.Restart(t, authConfOf(t, with))
		t.Run("a grant change, which leaves the callout's lines, reloads", func(t *testing.T) {
			changed := calloutClusteredHub()
			changed.Users[1].Permissions.Publish.Allow = []string{"notifications.>"}
			require.NoError(t, server.Reload(t, authConfOf(t, changed)))
		})
		t.Run("a user added to auth_users is refused", func(t *testing.T) {
			_, added := testnats.User(t)
			changed := calloutClusteredHub()
			changed.Users = append(changed.Users, authServiceUser())
			changed.Users[len(changed.Users)-1].Name, changed.Users[len(changed.Users)-1].NKey = "example-auth-b", added
			err := server.Reload(t, authConfOf(t, changed))
			require.ErrorContains(t, err, "config reload not supported for AuthCallout")
		})
		t.Run("another xkey is refused", func(t *testing.T) {
			changed := calloutClusteredHub()
			changed.AuthCallout.XKey = otherXKey(t)
			err := server.Reload(t, authConfOf(t, changed))
			require.ErrorContains(t, err, "config reload not supported for AuthCallout")
		})
	})
}

func collectingConn(t *testing.T, uri, seed string) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

type refusingAuthService struct {
	answered, failed atomic.Int64
}

func startRefusingAuthService(t *testing.T, uri, serviceSeed string, issuer, curve nkeys.KeyPair) *refusingAuthService {
	t.Helper()
	s := &refusingAuthService{}
	conn, err := testnats.ConnectSeed(t, uri, serviceSeed)
	require.NoError(t, err, "the auth service's user, in auth_users, connects without a callout")
	t.Cleanup(conn.Close)
	_, err = conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *natsgo.Msg) {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			s.failed.Add(1)
			return
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			s.failed.Add(1)
			return
		}
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		response.Error = "example: this stub admits no client"
		token, err := response.Encode(issuer)
		if err != nil {
			s.failed.Add(1)
			return
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil || m.Respond(sealed) != nil {
			s.failed.Add(1)
			return
		}
		s.answered.Add(1)
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return s
}

func TestAClusteredHubsSeededListenerSkipsTheCallout(t *testing.T) {
	t.Parallel()
	listenerSeed, listenerKey := testnats.User(t)
	serviceSeed, serviceKey := testnats.User(t)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuerKey, err := issuer.PublicKey()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	curveKey, err := curve.PublicKey()
	require.NoError(t, err)
	args := clusteredArgs()
	args.Tailnet.Listener.NKey = listenerKey
	service := authServiceUser()
	service.NKey = serviceKey
	args.Users = append(args.Users, service)
	args.AuthCallout = &nats.AuthCalloutArgs{Issuer: issuerKey, XKey: curveKey, ServiceUser: service.Name}
	conf := authConfOf(t, args)
	require.Contains(t, conf, "auth_callout {")
	_, uri := testnats.StartConfig(t, conf, nil, true)
	stub := startRefusingAuthService(t, uri, serviceSeed, issuer, curve)

	t.Run("the listener connects by its seed, and its listener grant holds", func(t *testing.T) {
		conn, errs := collectingConn(t, uri, listenerSeed)
		require.NoError(t, conn.Publish("notifications.example", nil))
		require.NoError(t, conn.Publish("outside.example", nil))
		awaitViolation(t, errs, `Publish to "outside.example"`)
	})
	t.Run("a client with no credential still becomes the session user, past the auth service", func(t *testing.T) {
		conn, errs := collectingConn(t, uri, "")
		_, err := conn.SubscribeSync(bus.DeliverSubject("another-session"))
		require.NoError(t, err)
		require.NoError(t, conn.Publish("_INBOX.another-session.reply", nil))
		require.NoError(t, conn.Publish("outside.example", nil))
		awaitViolation(t, errs, `Publish to "outside.example"`)
	})
	require.Zero(t, stub.answered.Load()+stub.failed.Load(), "the server asked the auth service about a keyed user or a client with no credential")

	t.Run("control: the listener's key out of auth_users is sent to the callout and refused", func(t *testing.T) {
		start := strings.Index(conf, "auth_users: [")
		require.NotEqual(t, -1, start, "the text has no auth_users")
		end := start + strings.Index(conf[start:], "\n")
		edited := conf[:start] + strings.Replace(conf[start:end], `"`+listenerKey+`", `, "", 1) + conf[end:]
		require.NotEqual(t, conf, edited, "the edit must take the listener's key out of auth_users")
		_, uri := testnats.StartConfig(t, edited, nil, true)
		stub := startRefusingAuthService(t, uri, serviceSeed, issuer, curve)
		_, err := testnats.ConnectSeed(t, uri, listenerSeed, natsgo.Timeout(testwait.UntilGiveUp(t)))
		require.ErrorIs(t, err, natsgo.ErrAuthorization, "the listener was admitted although auth_users does not list it and the auth service refuses every client")
		testwait.Until(t, "the stub to answer the listener's one request", func() (int64, bool) {
			answered := stub.answered.Load()
			return answered, answered == 1
		})
		require.Zero(t, stub.failed.Load(), "the stub could not answer a request")
	})
}

type admittingAuthService struct {
	admitted, refused, failed atomic.Int64
}

func startAdmittingAuthService(t *testing.T, uri, serviceSeed string, issuer, curve nkeys.KeyPair, token, machineID string) *admittingAuthService {
	t.Helper()
	s := &admittingAuthService{}
	grant := core.ListenerPermissions(machineID)
	conn, err := testnats.ConnectSeed(t, uri, serviceSeed)
	require.NoError(t, err, "the auth service's user, in auth_users, connects without a callout")
	t.Cleanup(conn.Close)
	_, err = conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *natsgo.Msg) {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			s.failed.Add(1)
			return
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			s.failed.Add(1)
			return
		}
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		admit := claims.ConnectOptions.Username == "service" && claims.ConnectOptions.Password == token
		if admit {
			user := jwt.NewUserClaims(claims.UserNkey)
			user.Audience = "$G"
			user.Name = "listener/" + machineID
			user.Expires = time.Now().Add(time.Hour).Unix()
			user.Pub.Allow.Add(grant.Publish.Allow...)
			user.Pub.Deny.Add(grant.Publish.Deny...)
			user.Sub.Allow.Add(grant.Subscribe.Allow...)
			user.Sub.Deny.Add(grant.Subscribe.Deny...)
			if response.Jwt, err = user.Encode(issuer); err != nil {
				s.failed.Add(1)
				return
			}
		} else {
			response.Error = "example: this stub admits the one listener token it was given"
		}
		encoded, err := response.Encode(issuer)
		if err != nil {
			s.failed.Add(1)
			return
		}
		sealed, err := curve.Seal([]byte(encoded), claims.Server.XKey)
		if err != nil || m.Respond(sealed) != nil {
			s.failed.Add(1)
			return
		}
		if admit {
			s.admitted.Add(1)
		} else {
			s.refused.Add(1)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return s
}

func unsignedListenerToken(account string) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	now := time.Now()
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}) + ".unsigned"
}

type hubConnection struct {
	Name           string `json:"name"`
	AuthorizedUser string `json:"authorized_user"`
}

func hubConnections(t *testing.T, server *testnats.Server, state string) []hubConnection {
	t.Helper()
	var connz struct {
		Connections []hubConnection `json:"connections"`
	}
	require.NoError(t, getJSON(server.MonitorURL()+"/connz?auth=1&limit=10000&state="+state, &connz), "the hub's /connz")
	return connz.Connections
}

func authorizedAs(connections []hubConnection, user string) int {
	n := 0
	for _, c := range connections {
		if c.AuthorizedUser == user {
			n++
		}
	}
	return n
}

func requireRunning(t *testing.T, process *cmdtest.Process, name string) {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("%s exited:\n%s", name, process.Output.String())
	default:
	}
}

func TestAClusteredHubsTokenListenerIsAdmittedThroughTheCallout(t *testing.T) {
	t.Parallel()
	const (
		machineID    = "envoy-hub"
		listenerUser = "listener/" + machineID
	)
	binary := buildLiveListener(t)
	serviceSeed, serviceKey := testnats.User(t)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuerKey, err := issuer.PublicKey()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	curveKey, err := curve.PublicKey()
	require.NoError(t, err)
	args := clusteredArgs()
	byToken(args.Tailnet.Listener)
	service := authServiceUser()
	service.NKey = serviceKey
	args.Users = append(args.Users, service)
	args.AuthCallout = &nats.AuthCalloutArgs{Issuer: issuerKey, XKey: curveKey, ServiceUser: service.Name}
	conf := authConfOf(t, args)
	require.Contains(t, conf, `auth_users: ["`+strings.Join([]string{keyA, keyB, keyC, keyD, serviceKey, keySessions}, `", "`)+`"]`,
		"auth_users lists the users' keys alone, and no key of the listener's")

	rendered := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredListenerName), "listener"))
	require.Equal(t, "/var/run/secrets/envoy/nats-token", rendered[bus.ServiceTokenFileEnvVar])
	require.NotContains(t, rendered, "NATS_NKEY_SEED_FILE")
	require.Equal(t, machineID, rendered["ENVOY_MACHINE_ID"])
	token := unsignedListenerToken("system:serviceaccount:envoy:" + clusteredListenerName)

	hub := func(t *testing.T) (*testnats.Server, string, *admittingAuthService) {
		t.Helper()
		server, uri := testnats.StartConfig(t, conf, []string{"-js"}, true)
		return server, uri, startAdmittingAuthService(t, uri, serviceSeed, issuer, curve, token, machineID)
	}
	start := func(t *testing.T, name, natsURL, presented string) *cmdtest.Process {
		t.Helper()
		file := ""
		if presented != "" {
			file = filepath.Join(t.TempDir(), "nats-token")
			require.NoError(t, os.WriteFile(file, []byte(presented), 0o600))
		}
		var listener *cmdtest.Process
		startFirstTime(t, name, func() ([]*cmdtest.Process, error) {
			var env []string
			for variable, value := range rendered {
				text, ok := value.(string)
				require.True(t, ok, "%s is rendered from a Secret, which this machine cannot read", variable)
				switch variable {
				case "PORT":
					text = strconv.Itoa(reservePorts(t, 1)[0])
				case "NATS_URLS":
					text = natsURL
				case bus.ServiceTokenFileEnvVar:
					if file == "" {
						continue
					}
					text = file
				}
				env = append(env, variable+"="+text)
			}
			cmd := exec.Command(binary)
			cmd.Env = env
			var err error
			listener, err = startReady(t, name, cmd, func(p *cmdtest.Process) error {
				if !strings.Contains(p.Output.String(), "envoy-listener listening") {
					return errors.New("not listening yet")
				}
				return nil
			})
			return []*cmdtest.Process{listener}, err
		})
		return listener
	}

	t.Run("the listener presenting its token is admitted as listener/envoy-hub", func(t *testing.T) {
		t.Parallel()
		server, uri, stub := hub(t)
		const name = "the listener with its token"
		listener := start(t, name, uri, token)
		testwait.Until(t, "a connection of the listener's admitted as "+listenerUser, func() ([]hubConnection, bool) {
			connections := hubConnections(t, server, "open")
			if authorizedAs(connections, listenerUser) > 0 {
				return connections, true
			}
			requireRunning(t, listener, name)
			return connections, false
		})
		require.NotZero(t, stub.admitted.Load(), "the stub admitted no request")
		require.Zero(t, stub.failed.Load(), "the stub could not answer a request")
	})

	t.Run("control: another token is refused, and no connection is ever listener/envoy-hub", func(t *testing.T) {
		t.Parallel()
		server, uri, stub := hub(t)
		const name = "the listener with another token"
		listener := start(t, name, uri, unsignedListenerToken("system:serviceaccount:envoy:another-account"))
		testwait.Until(t, "the stub's refusal of the listener's token", func() (int64, bool) {
			requireRunning(t, listener, name)
			refused := stub.refused.Load()
			return refused, refused > 0
		})
		require.Zero(t, authorizedAs(hubConnections(t, server, "all"), listenerUser),
			"a connection was admitted as %s with a token the stub refuses", listenerUser)
		requireRunning(t, listener, name)
		require.Zero(t, stub.admitted.Load(), "the stub admitted a token it was not given")
		require.Zero(t, stub.failed.Load(), "the stub could not answer a request")
	})

	t.Run("control: without NATS_SERVICE_TOKEN_FILE the listener becomes the session user", func(t *testing.T) {
		t.Parallel()
		server, uri, stub := hub(t)
		start(t, "the listener with no token file", uri, "")
		connections := testwait.Until(t, "a connection of the listener's as the session user", func() ([]hubConnection, bool) {
			connections := hubConnections(t, server, "all")
			return connections, slices.ContainsFunc(connections, func(c hubConnection) bool {
				return strings.HasPrefix(c.Name, "envoy") && c.AuthorizedUser == keySessions
			})
		})
		require.Zero(t, authorizedAs(connections, listenerUser), "a connection with no credential was admitted as %s", listenerUser)
		require.Zero(t, stub.admitted.Load()+stub.refused.Load()+stub.failed.Load(), "the server asked the auth service about a client with no credential")
	})
}
