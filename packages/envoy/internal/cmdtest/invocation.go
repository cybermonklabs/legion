package cmdtest

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/testcheckout"
)

// resolveBuild is shared by execution and description. In particular, a relative Dir is from
// the test package in the checkout, not the package's runfiles directory.
func resolveBuild(c Command) (Command, string, error) {
	if !filepath.IsAbs(c.Dir) {
		source, err := testcheckout.Find()
		if err != nil {
			return c, "", err
		}
		c.Dir = filepath.Join(source, c.Dir)
	}
	if c.Env == nil {
		c.Env = os.Environ()
	}
	return c, os.Getenv("ENVOY_TEST_GO_OVERLAY"), nil
}

func buildInvocation(c Command, overlay, binary string) *exec.Cmd {
	args := []string{"build", "-buildvcs=false", "-o", binary}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, c.Flags...)
	target := c.Target
	if target == "" {
		target = "."
	}
	cmd := exec.Command("go", append(args, target)...)
	cmd.Dir, cmd.Env = c.Dir, c.Env
	return cmd
}

// Describe writes the complete source-dependent invocations built by owners. Both this reader
// and BuildCommand use resolveBuild and buildInvocation. Only the output destination and nice
// scheduling are incidental. Environment changes are encoded relative to the caller, rather
// than copying its environment (which may contain credentials) into the transport.
func Describe(w io.Writer, owners map[string][]Command) error {
	type invocation struct {
		Owner     string   `json:"owner"`
		Directory string   `json:"directory"`
		Argv      []string `json:"argv"`
		Env       []string `json:"env,omitempty"`
		Unset     []string `json:"unset,omitempty"`
	}
	base := environment(os.Environ())
	var commands []invocation
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		for _, c := range owners[owner] {
			resolved, overlay, err := resolveBuild(c)
			if err != nil {
				return err
			}
			cmd := buildInvocation(resolved, overlay, c.Name)
			in := invocation{Owner: owner, Directory: cmd.Dir, Argv: cmd.Args[1:]}
			env := environment(cmd.Env)
			for key, value := range env {
				if original, ok := base[key]; !ok || original != value {
					in.Env = append(in.Env, key+"="+value)
				}
			}
			for key := range base {
				if _, ok := env[key]; !ok {
					in.Unset = append(in.Unset, key)
				}
			}
			slices.Sort(in.Env)
			slices.Sort(in.Unset)
			commands = append(commands, in)
		}
	}
	return json.NewEncoder(w).Encode(commands)
}

func environment(entries []string) map[string]string {
	result := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		result[key] = value
	}
	return result
}
