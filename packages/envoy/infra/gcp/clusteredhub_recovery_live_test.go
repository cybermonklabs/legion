//go:build natslive

package gcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testport"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func (r *clusteredHubRender) startArgs(t *testing.T, configDir, runDir, name string, entries map[string]string) []string {
	t.Helper()
	root := filepath.Join(runDir, "pod")
	for mounted, dir := range map[string]string{"etc/nats-config": configDir, "var/run/nats": runDir} {
		link := filepath.Join(root, mounted)
		require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
		if err := os.Symlink(dir, link); !errors.Is(err, os.ErrExist) {
			require.NoError(t, err)
		}
	}
	writeSwitch(t, root, entries)
	said, err := startInPod(t, stringList(t, podInitContainer(t, r.pod(t), "recovery-switch")["command"]), root, name).CombinedOutput()
	require.NoError(t, err, "%s", said)
	return podArgs(t, stringList(t, r.container(t, "nats")["args"]), map[string]string{"/var/run/nats/": filepath.Join(root, "var/run/nats") + "/"})
}

func liveHubWithAccounts(t *testing.T) (*gcp.ClusteredNatsHubArgs, string) {
	t.Helper()
	args := hubWithAccounts()
	seed, key := testnats.User(t)
	args.Users[1].NKey = key
	return args, seed
}

func administratorOf(account string) string {
	if account == natslayout.SourceGlobal {
		return "administrator"
	}
	return "administrator-" + account
}

// The pod gets the switch, which may be missing, and the recovery file beside the normal one. The recovery
// file is the normal file but for the port, the sign-in and the WebSocket, and it holds no ordinary login.
func TestClusteredNatsHubRendersTheRecoveryFile(t *testing.T) {
	t.Parallel()
	accounts := hubWithAccounts()
	accounts.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
	for _, row := range []struct {
		name, volume string
		args         *gcp.ClusteredNatsHubArgs
	}{
		{"without accounts", "config", liveHubArgs(newLiveHubKeys(t))},
		{"with accounts", hubfile.OwnVolume, accounts},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := renderClusteredHubArgs(t, liveHubKeys{}, row.args)
			require.Equal(t, recoverySwitchContainer(row.volume), podInitContainer(t, r.pod(t), "recovery-switch"))
			require.Contains(t, dig(t, r.pod(t), "spec", "volumes"), map[string]any{
				"name": "recovery-switch", "configMap": map[string]any{"name": recoverySwitchName, "optional": true},
			})
			require.Equal(t, []string{"--config", "/var/run/nats/start.conf"}, stringList(t, r.container(t, "nats")["args"]))

			parse := func(text string) map[string]any {
				parsed, err := conf.Parse(strings.NewReplacer("include auth.conf;", "", "$SERVER_NAME", "example-server").Replace(text))
				require.NoError(t, err, "%s", text)
				return parsed
			}
			ordinary, recovery := parse(r.natsConf), parse("RECOVERY_ADMINISTRATOR: example-hash\n"+r.recoveryConf)
			for _, key := range []string{"cluster", "http_port", "jetstream", "lame_duck_duration", "lame_duck_grace_period", "pid_file"} {
				require.Contains(t, ordinary, key)
			}
			delete(ordinary, "websocket")
			ordinary["port"] = int64(4322)
			users := func(name string) []any { return []any{map[string]any{"user": name, "password": "example-hash"}} }
			if row.args.AccountLayout == "" {
				require.Equal(t, map[string]any{"users": users("administrator")}, recovery["authorization"])
			} else {
				require.Equal(t, map[string]any{"jetstream": "enabled", "users": users("administrator-JETSTREAM")}, dig(t, recovery, "accounts", natslayout.JetStreamAccount))
				require.Empty(t, dig(t, recovery, "accounts", natslayout.ClientsAccount))
			}
			for _, key := range []string{"RECOVERY_ADMINISTRATOR", "accounts", "authorization"} {
				delete(recovery, key)
			}
			require.Equal(t, ordinary, recovery)
			require.NotContains(t, r.recoveryConf, "nkey")
			for _, service := range r.manifests {
				if service["kind"] == "Service" {
					require.NotContains(t, fmt.Sprint(service["spec"]), "4322")
				}
			}
		})
	}
}

func (s *hubServer) recoveryURL() string {
	return "nats://" + net.JoinHostPort(s.host, strconv.Itoa(s.recovery))
}

func startRecoverableHub(t *testing.T, r *clusteredHubRender, count int) []*hubServer {
	t.Helper()
	natsServer, host := hubFixturePath(t, natsServerTool), testport.LoopbackIP().String()
	return startHubServers(t, "the hub's servers", host, 3, func(ports []int) []*hubServer {
		servers := r.newHubCluster(t, natsServer, host, ports)
		for i, port := range reservePortsOn(t, host, len(servers)) {
			s := servers[i]
			s.recovery = port
			local := strings.NewReplacer(`"store_dir": "/data"`, fmt.Sprintf(`"store_dir": %q`, filepath.Join(s.dir, "data")),
				`"port": 4222`, fmt.Sprintf(`"port": %d`, s.client), `"port": 4322`, fmt.Sprintf(`"port": %d`, s.recovery))
			for name, text := range map[string]string{"nats.conf": r.natsConf, "recovery.conf": r.recoveryConf} {
				require.NoError(t, os.WriteFile(filepath.Join(s.dir, name), []byte(local.Replace(text)), 0o600))
			}
		}
		return servers[:count]
	})
}

func (r *clusteredHubRender) restartWithSwitch(t *testing.T, servers []*hubServer, entries map[string]string) {
	t.Helper()
	for _, s := range servers {
		s.proc.Terminate(t)
	}
	for _, s := range servers {
		s.proc.WaitExit(t, "SIGTERM")
		s.podArgs = r.startArgs(t, s.dir, s.dir, s.name, entries)
		s.start(t)
	}
}

func administrate(t *testing.T, url, account string) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(url, natsgo.UserInfo(administratorOf(account), recoverySecret), natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	msg, err := conn.RequestWithContext(testnats.Context(t), "$SYS.REQ.USER.INFO", nil)
	require.NoError(t, err)
	var user struct {
		Data struct {
			Account     string          `json:"account"`
			Permissions json.RawMessage `json:"permissions"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &user))
	require.Equal(t, account, user.Data.Account)
	require.Empty(t, user.Data.Permissions, "the administrator has every right in %s", account)
	return conn
}

func requireNoListener(t *testing.T, host string, port int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), testwait.UntilGiveUp(t))
	if err == nil {
		_ = conn.Close()
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, "a client reaches port %d", port)
}

func restoreFromASnapshot(t *testing.T, conn *natsgo.Conn, stream string) {
	t.Helper()
	ask := func(subject string, body, answer any) {
		t.Helper()
		data, err := json.Marshal(body)
		require.NoError(t, err)
		msg, err := conn.RequestWithContext(testnats.Context(t), subject, data)
		require.NoError(t, err)
		require.NotContains(t, string(msg.Data), `"error"`, subject)
		require.NoError(t, json.Unmarshal(msg.Data, answer))
	}
	inbox := conn.NewRespInbox()
	chunks, err := conn.SubscribeSync(inbox)
	require.NoError(t, err)
	var held struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
	}
	ask("$JS.API.STREAM.SNAPSHOT."+stream, map[string]any{"deliver_subject": inbox}, &held)
	var copied [][]byte
	for {
		chunk, err := chunks.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err)
		if len(chunk.Data) == 0 {
			break
		}
		copied = append(copied, chunk.Data)
		if chunk.Reply != "" {
			require.NoError(t, chunk.Respond(nil))
		}
	}
	require.NotEmpty(t, copied)

	js := jetStream(t, conn, testnats.MaxWait(t))
	require.NoError(t, js.DeleteStream(stream))
	_, err = js.StreamInfo(stream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound)

	var restore struct {
		Deliver string `json:"deliver_subject"`
	}
	ask("$JS.API.STREAM.RESTORE."+stream, held, &restore)
	var answer *natsgo.Msg
	within(t, "a server takes the first part of the copy", func() (err error) {
		answer, err = conn.RequestWithContext(testnats.Context(t), restore.Deliver, copied[0])
		return err
	})
	require.NotContains(t, string(answer.Data), `"error"`)
	for _, chunk := range append(copied[1:], nil) {
		answer, err = conn.RequestWithContext(testnats.Context(t), restore.Deliver, chunk)
		require.NoError(t, err)
		require.NotContains(t, string(answer.Data), `"error"`)
	}
}

func (s *hubServer) stores() (map[string]string, error) {
	var jsz struct {
		Accounts []struct {
			Name    string `json:"name"`
			Streams []struct {
				Name  string `json:"name"`
				State struct {
					Messages uint64 `json:"messages"`
					First    uint64 `json:"first_seq"`
					Last     uint64 `json:"last_seq"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := s.monitorJSON("/jsz?accounts=true&streams=true", &jsz); err != nil {
		return nil, err
	}
	stores := map[string]string{}
	for _, account := range jsz.Accounts {
		for _, stream := range account.Streams {
			stores[account.Name+" "+stream.Name] = fmt.Sprintf("%d messages, %d to %d", stream.State.Messages, stream.State.First, stream.State.Last)
		}
	}
	return stores, nil
}

// While the servers run the recovery file, nobody connects on the clients' port, and on the other one only
// the administrator, who finds the stores and puts a lost one back. It is there for an ordinary login once
// the switch is empty and the servers have started again.
func TestClusteredNatsHubRecovery(t *testing.T) {
	t.Parallel()
	keys := newLiveHubKeys(t)
	accounts, seed := liveHubWithAccounts(t)
	for _, row := range []struct {
		name, seed, account string
		args                *gcp.ClusteredNatsHubArgs
	}{
		{"without accounts", keys.operatorSeed, natslayout.SourceGlobal, liveHubArgs(keys)},
		{"with accounts", seed, natslayout.JetStreamAccount, accounts},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := renderClusteredHubArgs(t, keys, row.args)
			servers := startRecoverableHub(t, r, 3)
			ordinary := connectHub(t, []string{servers[0].url()}, row.seed)
			js := jetStream(t, ordinary, natsgo.MaxWait(500*time.Millisecond))
			for _, stream := range []string{"KEPT", "LOST"} {
				within(t, "an ordinary login makes the stream "+stream, func() error {
					_, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{strings.ToLower(stream)}, Replicas: 3})
					return err
				})
			}
			ordinary.Close()

			r.restartWithSwitch(t, servers, map[string]string{"administrator": recoverySecretHash + "\n"})
			var admin *natsgo.Conn
			for _, s := range servers {
				admin = administrate(t, s.recoveryURL(), row.account)
				requireNoListener(t, s.host, s.client)
				for login, option := range map[string]natsgo.Option{
					"an ordinary login": seedOption(t, row.seed), "no login": natsgo.Name("none"), "a wrong secret": natsgo.UserInfo(administratorOf(row.account), "wrong"),
				} {
					_, err := natsgo.Connect(s.recoveryURL(), option, natsgo.Timeout(testwait.UntilGiveUp(t)))
					require.True(t, errors.Is(err, natsgo.ErrAuthorization) || errors.Is(err, natsgo.ErrNkeysNotSupported), "%s: %v", login, err)
				}
				within(t, "the server lists the administrator alone, and no refused login any more", func() error {
					var connz struct {
						Connections []struct {
							User string `json:"authorized_user"`
						} `json:"connections"`
					}
					if err := s.monitorJSON("/connz?auth=true", &connz); err != nil {
						return err
					}
					if len(connz.Connections) == 0 {
						return errors.New("it lists no connection")
					}
					for _, connection := range connz.Connections {
						if connection.User != administratorOf(row.account) {
							return fmt.Errorf("it lists the user %q", connection.User)
						}
					}
					return nil
				})
			}
			js = jetStream(t, admin, natsgo.MaxWait(500*time.Millisecond))
			within(t, "the administrator finds both stores", func() error {
				if names := streamNames(js); !slices.Equal(names, []string{"KEPT", "LOST"}) {
					return fmt.Errorf("the account holds %q", names)
				}
				return nil
			})
			for i := range 3 {
				within(t, fmt.Sprintf("message %d is stored", i+1), func() error {
					_, err := js.Publish("lost", []byte(strconv.Itoa(i+1)), natsgo.MsgId(strconv.Itoa(i+1)))
					return err
				})
			}
			restoreFromASnapshot(t, admin, "LOST")
			within(t, "each server holds the same messages of each store", func() error {
				first, err := servers[0].stores()
				if err != nil {
					return err
				}
				for _, s := range servers {
					stores, err := s.stores()
					if err != nil {
						return err
					}
					if len(stores) != 2 || stores[row.account+" LOST"] != "3 messages, 1 to 3" || !maps.Equal(stores, first) {
						return fmt.Errorf("%s holds %q, and %s %q", s.name, stores, servers[0].name, first)
					}
				}
				return nil
			})

			r.restartWithSwitch(t, servers, nil)
			for _, s := range servers {
				ordinary = connectHub(t, []string{s.url()}, row.seed)
				requireNoListener(t, s.host, s.recovery)
			}
			js = jetStream(t, ordinary, natsgo.MaxWait(500*time.Millisecond))
			within(t, "an ordinary login reads the restored stream", func() error {
				info, err := js.StreamInfo("LOST")
				if err != nil {
					return err
				}
				last, err := js.GetMsg("LOST", 3)
				if err == nil && (info.State.Msgs != 3 || string(last.Data) != "3") {
					err = fmt.Errorf("it holds %d messages, and the last is %q", info.State.Msgs, last.Data)
				}
				return err
			})
		})
	}
}

func streamNames(js natsgo.JetStreamContext) []string {
	var names []string
	for name := range js.StreamNames() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func jetStream(t *testing.T, conn *natsgo.Conn, wait natsgo.JSOpt) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(wait)
	require.NoError(t, err)
	return js
}

// Each account that holds a store has an administrator of its own, and no other account has one.
func TestTheAdministratorSignsInToEachAccountThatHoldsAStore(t *testing.T) {
	t.Parallel()
	args := hubWithAccounts()
	args.AccountLayout = string(natslayout.StepContainment)
	args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
	r := renderClusteredHubArgs(t, liveHubKeys{}, args)
	servers := startRecoverableHub(t, r, 1)
	r.restartWithSwitch(t, servers, map[string]string{"administrator": recoverySecretHash})
	in, err := natslayout.TopologyInputs(nil)
	require.NoError(t, err)
	declared, err := natslayout.Declared(natslayout.StepContainment, in)
	require.NoError(t, err)
	stores := 0
	for _, account := range declared.Accounts {
		if account.JetStream != nil {
			stores++
			administrate(t, servers[0].recoveryURL(), account.Name)
			continue
		}
		_, err := natsgo.Connect(servers[0].recoveryURL(), natsgo.UserInfo(administratorOf(account.Name), recoverySecret), natsgo.Timeout(testwait.UntilGiveUp(t)))
		require.ErrorIs(t, err, natsgo.ErrAuthorization, account.Name)
	}
	require.Greater(t, stores, 1)
}
