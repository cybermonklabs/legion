package cmdtest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// AnotherServerEnv names a nats-server file that takes the place of go.mod's in each server that the tests
// start from it, as <SHA-256>:<absolute path>. A command that names flags, an environment or an overlay of
// its own keeps its own build.
const AnotherServerEnv = "ENVOY_TEST_NATS_SERVER"

const (
	serverCommand = "nats-server"
	serverModule  = "github.com/nats-io/nats-server/v2"
)

var anotherServers sync.Map

// AnotherServer is the file that AnotherServerEnv names, or nothing where the run names none. A file whose
// sum is not the one that stands beside it is an error.
func AnotherServer() (string, error) {
	setting := os.Getenv(AnotherServerEnv)
	if setting == "" {
		return "", nil
	}
	checked, _ := anotherServers.LoadOrStore(setting, sync.OnceValues(func() (string, error) { return checkedServer(setting) }))
	return checked.(func() (string, error))()
}

func checkedServer(setting string) (string, error) {
	want, path, _ := strings.Cut(setting, ":")
	if sum, err := hex.DecodeString(want); err != nil || len(sum) != sha256.Size || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s is %q, want <SHA-256>:<absolute path>", AnotherServerEnv, setting)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", AnotherServerEnv, err)
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", fmt.Errorf("%s: read %s: %w", AnotherServerEnv, path, err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != strings.ToLower(want) {
		return "", fmt.Errorf("%s: %s has the SHA-256 %s, want %s", AnotherServerEnv, path, got, want)
	}
	return path, nil
}

func (c Command) isModulesServer() bool {
	return c.Name == serverCommand && c.Target == serverModule && len(c.Flags) == 0 && c.Env == nil &&
		os.Getenv("ENVOY_TEST_GO_OVERLAY") == ""
}
