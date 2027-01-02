//go:build onemachine

package singlenodetest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	listenerURL = "http://127.0.0.1:9020"
	hubURL      = "nats://127.0.0.1:4222"
	monitorURL  = "http://127.0.0.1:8222"

	sender   = "ses_sender"
	receiver = "ses_receiver"
)

type setup []string

// TestTheOneMachineSetup starts the setup with Docker Compose on a machine that holds none.
// scripts/e2e/one-machine-setup.sh runs it, keeps the containers' logs and removes the setup.
func TestTheOneMachineSetup(t *testing.T) {
	require.NotEmpty(t, os.Getenv("ENVOY_IMAGE_TAG"), "ENVOY_IMAGE_TAG names the Envoy image of this checkout")
	const ofSetup = "label=com.docker.compose.project=envoy-single-node"
	require.Empty(t, command(t, "docker", "ps", "--all", "--quiet", "--filter", ofSetup)+command(t, "docker", "volume", "ls", "--quiet", "--filter", ofSetup),
		"this machine holds the setup, and the test would take it over")
	current, earlier := currentSetup(), setup{"testdata/earlier.compose.yml"}

	earlier.compose(t, "up", "-d", "--wait")
	require.False(t, readHub(t).syncsEachWrite, "the earlier setup already forces each message to disk, so the move shows nothing")
	register(t, sender)
	register(t, receiver)

	for _, c := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"refused", func(t *testing.T) {
			before := readHub(t)
			init := append([]string{"docker"}, current.arguments([]string{"run", "--rm", "init"})...)
			out, err := try(t, "env", append([]string{"ENVOY_IMAGE_TAG=latest"}, init...)...)
			require.Error(t, err, "init takes the tag latest")
			require.Contains(t, out, "ENVOY_IMAGE_TAG=latest names another release")
			command(t, "sudo", "-n", "useradd", "--no-create-home", "--uid", "61102", "clash")
			out, err = try(t, "env", init...)
			command(t, "sudo", "-n", "userdel", "clash")
			require.Error(t, err, "init takes a number that a user of the machine has")
			require.Contains(t, out, "the user clash of this machine has the number 61102")
			require.Equal(t, before, readHub(t), "a refused init stopped NATS")
		}},
		{"move-in-place", func(t *testing.T) {
			send(t, "before the move")
			current.compose(t, "run", "--rm", "init")
			current.compose(t, "up", "-d", "--wait")
			current.compose(t, "restart", "nats")
			awaitSetup(t, "")
			require.True(t, readHub(t).syncsEachWrite, "NATS answers a write before it is on disk")
			receive(t, attend(t), "before the move")
		}},
		{"stores", func(t *testing.T) {
			args := readCompose(t, filepath.Join(composeDir, "single-node.compose.yml")).Services["stores"].Command
			require.Equal(t, []string{"topology", "apply"}, args[:2])
			args[1] = "check"
			for i, arg := range args {
				args[i] = composeDefault.ReplaceAllString(arg, "$1")
			}
			current.compose(t, append([]string{"run", "--rm", "--no-deps", "stores"}, args...)...)
		}},
		{"databases", func(t *testing.T) {
			const login, listener = "61105", "61103"
			sql := func(number, user, database, statement string) (string, error) {
				return try(t, "docker", current.arguments([]string{"run", "--rm", "--no-deps", "--user", number + ":" + number, "--entrypoint", "psql", "databases",
					"--no-psqlrc", "--no-password", "--tuples-only", "--no-align", "--username=" + user, "--dbname=" + database, "--command=" + statement})...)
			}
			current.compose(t, "run", "--rm", "databases")
			out, err := sql(login, "login", "login", "CREATE TABLE kept AS SELECT 'before the second run' AS word")
			require.NoError(t, err, "the number of the login program does not open its database: %s", out)
			for _, stranger := range []struct{ number, user, database string }{
				{listener, "login", "login"}, {login, "postgres", "postgres"}, {login, "login", "postgres"},
			} {
				out, err := sql(stranger.number, stranger.user, stranger.database, "SELECT 1")
				require.Error(t, err, "%+v got in", stranger)
				require.Regexp(t, "Peer authentication failed|no pg_hba.conf entry", out, "%+v", stranger)
			}
			current.compose(t, "run", "--rm", "databases")
			out, err = sql(login, "login", "login", "SELECT word FROM kept")
			require.NoError(t, err, out)
			require.Contains(t, out, "before the second run")
		}},
		{"second-up", func(t *testing.T) {
			send(t, "before the second up")
			before := readHub(t)
			current.compose(t, "up", "-d", "--wait")
			require.Equal(t, before, readHub(t), "the second up started NATS anew")
			require.Contains(t, current.compose(t, "logs", "--no-log-prefix", "init"), "kept /run/envoy/stores-seed/stores.seed")
			receive(t, attend(t), "before the second up")
		}},
		{"docker-restart", func(t *testing.T) {
			send(t, "before Docker stopped")
			before := readHub(t)
			command(t, "sudo", "-n", "systemctl", "restart", "docker")
			awaitSetup(t, before.start)
			require.True(t, readHub(t).syncsEachWrite, "NATS lost its settings file with Docker's restart")
			session := attend(t)
			receive(t, session, "before Docker stopped")
			send(t, "after Docker's restart")
			receive(t, session, "after Docker's restart")
		}},
	} {
		if !t.Run(c.name, c.run) {
			return
		}
	}
}

func awaitSetup(t *testing.T, earlierStart string) {
	t.Helper()
	testwait.Until(t, "NATS and the listener answer after the restart", func() (error, bool) {
		now, err := askHub(t.Context())
		if err == nil && now.start == earlierStart {
			err = errors.New("NATS still runs from " + earlierStart)
		}
		if err == nil {
			_, err = answer(t.Context(), http.MethodGet, listenerURL+"/readyz", nil)
		}
		return err, err == nil
	})
}

func currentSetup() setup {
	return setup{filepath.Join(composeDir, "single-node.compose.yml"), "testdata/limits.compose.yml"}
}

func (s setup) compose(t *testing.T, args ...string) string {
	t.Helper()
	return command(t, "docker", s.arguments(args)...)
}

func (s setup) arguments(args []string) []string {
	all := []string{"compose", "-p", "envoy-single-node"}
	for _, file := range s {
		all = append(all, "-f", file)
	}
	return append(all, args...)
}

func command(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := try(t, name, args...)
	require.NoError(t, err, "%s %s:\n%s", name, strings.Join(args, " "), out)
	return out
}

func try(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), name, args...).CombinedOutput()
	return string(out), err
}

func answer(ctx context.Context, method, url string, body any) ([]byte, error) {
	var sent io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		sent = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, sent)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s %s answered %d: %s", method, url, resp.StatusCode, got)
	}
	return got, nil
}

type runningHub struct {
	start          string
	syncsEachWrite bool
}

func askHub(ctx context.Context) (runningHub, error) {
	data, err := answer(ctx, http.MethodGet, monitorURL+"/varz", nil)
	if err != nil {
		return runningHub{}, err
	}
	var varz struct {
		Start     string `json:"start"`
		JetStream struct {
			Config struct {
				SyncAlways bool `json:"sync_always"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	err = json.Unmarshal(data, &varz)
	return runningHub{start: varz.Start, syncsEachWrite: varz.JetStream.Config.SyncAlways}, err
}

func readHub(t *testing.T) runningHub {
	t.Helper()
	hub, err := askHub(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, hub.start)
	return hub
}

func register(t *testing.T, session string) {
	t.Helper()
	body := listenerwire.SubscribeRequest{
		SessionID: session, Dir: "/work", Topics: []string{"notifications.agent." + session}, Title: session,
		Capabilities: []string{}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true},
	}
	testwait.Until(t, "the registration of "+session, func() (error, bool) {
		_, err := answer(t.Context(), http.MethodPost, listenerURL+"/v1/interests/subscribe", body)
		return err, err == nil
	})
}

func send(t *testing.T, message string) {
	t.Helper()
	body := listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: message},
		TargetSession: receiver,
	}
	_, err := answer(t.Context(), http.MethodPost, listenerURL+"/v1/messages/send", body)
	require.NoError(t, err)
}

func attend(t *testing.T) *listenertest.StandIn {
	t.Helper()
	session := listenertest.StartStandIn(t, testnats.Connect(t, hubURL), receiver, listenertest.Done)
	register(t, receiver)
	return session
}

func receive(t *testing.T, session *listenertest.StandIn, message string) {
	t.Helper()
	for {
		frame := string(session.Next(t).Msg.Data)
		if strings.Contains(frame, message) {
			return
		}
		t.Logf("%s got another message first: %s", receiver, frame)
	}
}
