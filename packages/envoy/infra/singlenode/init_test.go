package singlenode_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/singlenode"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type firstStart struct {
	seed, keys, logins string
	number             int
}

func newFirstStart(t *testing.T) firstStart {
	t.Helper()
	number := os.Getuid()
	if number == 0 {
		number = 61102
	}
	return firstStart{seed: t.TempDir(), keys: t.TempDir(), logins: t.TempDir(), number: number}
}

func (f firstStart) run(args ...string) (int, string) {
	var out bytes.Buffer
	all := append([]string{
		"init", fmt.Sprintf("--user=stores:%d", f.number), fmt.Sprintf("--user=login:%d", f.number), "--passwd=/dev/null", "--image-tag=105.0.0",
		"--stores-seed=" + f.seed, "--login-keys=" + f.keys, "--hub-logins=" + f.logins,
	}, args...)
	return singlenode.Command(all, &out, &out), out.String()
}

var madeFiles = []string{"stores.seed", "login.seed", "issuer.seed", "xkey.seed", "hub-keys", "logins.conf"}

func (f firstStart) path(name string) string {
	switch name {
	case "stores.seed":
		return filepath.Join(f.seed, name)
	case "logins.conf":
		return filepath.Join(f.logins, name)
	}
	return filepath.Join(f.keys, name)
}

func (f firstStart) files(t *testing.T) map[string]string {
	t.Helper()
	held := map[string]string{}
	for _, name := range madeFiles {
		data, err := os.ReadFile(f.path(name))
		require.NoError(t, err)
		held[name] = string(data)
	}
	return held
}

func startHub(t *testing.T, settings string) *natsserver.Server {
	t.Helper()
	opts, err := natsserver.ProcessConfigFile(settings)
	require.NoError(t, err)
	opts.Host, opts.Port, opts.NoSigs = "127.0.0.1", -1, true
	server, _ := testnats.StartOptions(t, opts)
	return server
}

func connect(t *testing.T, server *natsserver.Server, options ...nats.Option) error {
	t.Helper()
	conn, err := nats.Connect(server.ClientURL(), append(options, nats.Timeout(testwait.UntilGiveUp(t)))...)
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

func TestTheHubLetsInTheTwoLoginsThatInitMadeAndNoOther(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	made := first.files(t)
	hub := startHub(t, first.path("logins.conf"))

	require.NoError(t, connect(t, hub, testnats.SeedOption(t, made["stores.seed"])), "the login of the stores")
	require.NoError(t, connect(t, hub, testnats.SeedOption(t, made["login.seed"])), "the login of the program that answers each sign-in")
	stranger, _ := testnats.User(t)
	require.ErrorIs(t, connect(t, hub, testnats.SeedOption(t, stranger)), nats.ErrAuthorization, "a login that the hub does not know")
}

func TestALaterInitKeepsEachKey(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	made := first.files(t)

	code, out = first.run()
	require.Zero(t, code, out)
	require.Equal(t, made, first.files(t))

	for _, lost := range []string{"hub-keys", "logins.conf"} {
		require.NoError(t, os.Remove(first.path(lost)))
	}
	code, out = first.run()
	require.Zero(t, code, out)
	require.Equal(t, made, first.files(t), "a lost file made other keys")
}

func TestInitReplacesNoFileThatItCannotRead(t *testing.T) {
	t.Parallel()
	server, err := nkeys.CreateServer()
	require.NoError(t, err)
	anotherKind, err := server.Seed()
	require.NoError(t, err)
	for _, name := range []string{"stores.seed", "login.seed", "issuer.seed", "xkey.seed"} {
		for what, held := range map[string]string{"cut-off": "SU", "another-kind": string(anotherKind)} {
			t.Run(name+"/"+what, func(t *testing.T) {
				t.Parallel()
				first := newFirstStart(t)
				path := first.path(name)
				require.NoError(t, os.WriteFile(path, []byte(held), 0o600))
				for _, dir := range []string{first.seed, first.keys} {
					require.NoError(t, os.Chmod(dir, 0o750))
				}
				code, out := first.run()
				require.Equal(t, 1, code, out)
				require.Contains(t, out, path)
				require.NotContains(t, out, string(anotherKind))
				kept, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, held, string(kept))
				for _, made := range madeFiles {
					if made != name {
						require.NoFileExists(t, first.path(made))
					}
				}
				for _, dir := range []string{first.seed, first.keys} {
					info, err := os.Stat(dir)
					require.NoError(t, err)
					require.Equal(t, os.ModeDir|0o750, info.Mode(), "init changed a directory beside a seed that it cannot read")
				}
			})
		}
	}
}

func TestInitGivesTheSeedToTheOwnerThatItsCallerNames(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	first.number++
	code, out = first.run()
	if os.Geteuid() != 0 {
		require.Equal(t, 1, code, "init kept to itself what it may not give away: %s", out)
		require.Contains(t, out, "chown "+first.seed)
		return
	}
	require.Zero(t, code, out)
	for _, path := range []string{first.seed, first.path("stores.seed")} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.EqualValues(t, first.number, info.Sys().(*syscall.Stat_t).Uid, path)
	}
}

func TestInitGivesAServiceItsDirectory(t *testing.T) {
	t.Parallel()
	first, data := newFirstStart(t), t.TempDir()
	kept := filepath.Join(data, "kept")
	require.NoError(t, os.WriteFile(kept, nil, 0o600))
	code, out := first.run("--user=postgres:61104", "--directory=postgres:"+data)
	if os.Geteuid() != 0 {
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "chown "+data)
		return
	}
	require.Zero(t, code, out)
	for path, number := range map[string]int{data: 61104, kept: 0} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.EqualValues(t, number, info.Sys().(*syscall.Stat_t).Uid, path)
	}
}

func TestEachSeedIsItsOwnersAlone(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	modes := map[string]os.FileMode{first.seed: os.ModeDir | 0o700, first.keys: os.ModeDir | 0o700}
	for name, held := range first.files(t) {
		modes[first.path(name)] = 0o600
		if filepath.Ext(name) == ".seed" {
			require.NotContains(t, out, held, "init printed a seed")
		}
	}
	modes[first.path("logins.conf")] = 0o644
	for path, mode := range modes {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode(), path)
	}
}

func TestInitMakesNothingOnAMachineThatItRefuses(t *testing.T) {
	t.Parallel()
	passwd := filepath.Join(t.TempDir(), "passwd")
	require.NoError(t, os.WriteFile(passwd, []byte(`root:x:0:0:root:/root:/bin/bash
#gone:x:61104:1000::/home/gone:/bin/bash
alice:x:061103:1000::/home/alice:/bin/bash
+::::::
`), 0o600))
	for name, refused := range map[string]struct {
		args []string
		says string
	}{
		"a-number-that-a-user-has": {[]string{"--user=listener:61103", "--passwd=" + passwd}, "alice of this machine has the number 61103, which the service listener"},
		"no-list-of-users":         {[]string{"--passwd=" + passwd + "-gone"}, passwd + "-gone"},
		"the-tag-latest":           {[]string{"--image-tag=latest"}, "ENVOY_IMAGE_TAG=105.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := newFirstStart(t)
			code, out := first.run(refused.args...)
			require.Equal(t, 1, code, out)
			require.Contains(t, out, refused.says)
			require.NoFileExists(t, first.path("stores.seed"))
			require.NoFileExists(t, first.path("logins.conf"))
		})
	}
	first := newFirstStart(t)
	code, out := first.run("--user=listener:61104", "--passwd="+passwd)
	require.Zero(t, code, out)
}

func TestInitRefusesACommandThatItCannotServe(t *testing.T) {
	t.Parallel()
	whole := func(more ...string) []string {
		return append([]string{"init", "--user=login:61105", "--passwd=a", "--image-tag=105.0.0", "--stores-seed=b", "--login-keys=c", "--hub-logins=d"}, more...)
	}
	for name, args := range map[string][]string{
		"no-command": nil, "another-command": {"start"},
		"no-number-for-the-stores": whole("--user=listener:61103"), "a-user-by-name": whole("--user=stores:envoy"), "root": whole("--user=stores:0"),
		"two-numbers-for-one": whole("--user=stores:61102", "--user=stores:61103"),
		"no-seed-directory":   whole("--user=stores:61102", "--stores-seed="), "no-logins-directory": whole("--user=stores:61102", "--hub-logins="),
		"no-keys-directory": whole("--user=stores:61102", "--login-keys="),
		"no-list-of-users":  whole("--user=stores:61102", "--passwd="), "no-tag": whole("--user=stores:61102", "--image-tag="),
		"another-argument": whole("--user=stores:61102", "c"), "a-directory-of-nobody": whole("--user=stores:61102", "--directory=/data"),
		"a-directory-of-a-stranger": whole("--user=stores:61102", "--directory=postgres:/data"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errs bytes.Buffer
			require.Equal(t, 2, singlenode.Command(args, &out, &errs))
			require.Contains(t, errs.String(), "usage: envoy-infra single-node init")
			require.Empty(t, out.String())
		})
	}
}
