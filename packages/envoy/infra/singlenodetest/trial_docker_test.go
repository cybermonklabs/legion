//go:build onemachine

package singlenodetest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheServicesStartInDocker starts the setup with its services over an earlier one that runs, with the
// test's own sign-in, and then restarts Docker.
func TestTheServicesStartInDocker(t *testing.T) {
	current, earlier := currentSetup(), setup{"testdata/earlier.compose.yml"}
	volume := func(name string) string {
		return strings.TrimSpace(command(t, "docker", "volume", "inspect", "--format", "{{.Mountpoint}}", "envoy-single-node_"+name))
	}
	earlier.compose(t, "up", "-d", "--wait")
	register(t, sender)
	register(t, receiver)
	send(t, "before the move")
	makeRoleStores(t, hubURL)

	current.compose(t, "up", "-d", "--wait", "nats")
	t.Log(current.compose(t, "run", "--rm", "stores"))

	keys := filepath.Join(t.TempDir(), "keys")
	command(t, "sudo", "-n", "cp", "-r", volume("login-keys"), keys)
	command(t, "sudo", "-n", "chown", "-R", strings.TrimSpace(command(t, "id", "-u")), keys)
	signIn := startSignIn(t, hubURL, keys, readCompose(t, "testdata/sign-in.compose.yml").Services["login"].Environment["BROKER_NATS_SERVICES"])
	for name, number := range map[string]string{"listener": "61103", "role-service": "61106", "fanout": "61107", "read-service": "61108"} {
		token := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(token, []byte(signIn.token(t, name)), 0o600))
		command(t, "sudo", "-n", "install", "-m", "0600", "-o", number, "-g", number, token, filepath.Join(volume(name+"-token"), "token"))
	}

	current.compose(t, "up", "-d", "--wait", "--remove-orphans")
	hub := readHub(t)
	t.Log(current.compose(t, "ps", "--all"))

	command(t, "sudo", "-n", "systemctl", "restart", "docker")
	testwait.Until(t, "each service is healthy after Docker's restart", func() (string, bool) {
		now, err := askHub(t.Context())
		if err != nil || now.start == hub.start {
			return "NATS has not started again", false
		}
		out, err := try(t, "docker", current.arguments([]string{"ps", "--format", "{{.Service}} {{.Health}}"})...)
		healthy := 0
		for line := range strings.Lines(out) {
			if strings.HasSuffix(strings.TrimSpace(line), " healthy") {
				healthy++
			}
		}
		return out, err == nil && healthy == 6
	})
	t.Logf("%s", signIn.log)
}
