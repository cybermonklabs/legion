//go:build linux

package buildversion_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// recordsCalls stands in for go and for the script that gives the infra program its flags, so that the image's
// build step runs without a compiler. It writes each call of go build as one line.
var recordsCalls = map[string]string{
	"bin/go": `#!/bin/sh
case $1 in
build) printf '%s ' "$@" >>"$CALLS" && echo >>"$CALLS" ;;
version) echo "buildversion.commit=$LEGION_COMMIT" ;;
esac
`,
	"scripts/nats-server-stamp.sh": "#!/bin/sh\necho \"-ldflags=$1\"\n",
	"infra/go.mod":                 "",
}

func TestTheImageBuildsAndStampsEachProgramThatItCopies(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile("../../docker/Dockerfile")
	require.NoError(t, err)
	step := regexp.MustCompile(`(?ms)^RUN (if \[ -n "\$LEGION_COMMIT" \].*?)\n\n`).FindSubmatch(dockerfile)
	require.NotNil(t, step)
	dir, commit := t.TempDir(), strings.Repeat("0123456789", 4)
	calls := filepath.Join(dir, "calls")
	for name, text := range recordsCalls {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o755))
	}
	command := exec.CommandContext(testwait.Context(t), "sh", "-c", string(step[1]))
	command.Dir = dir
	command.Env = []string{"PATH=" + filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"), "CALLS=" + calls, "LEGION_COMMIT=" + commit}
	said, err := command.CombinedOutput()
	require.NoError(t, err, "%s", said)

	written, err := os.ReadFile(calls)
	require.NoError(t, err)
	output := regexp.MustCompile(` -o (/out/\S+) `)
	var built []string
	for call := range strings.Lines(string(written)) {
		outputs := output.FindAllStringSubmatch(call, -1)
		require.Len(t, outputs, 1, "one call of go build takes one program: %s", call)
		require.Contains(t, call, "-X github.com/sjawhar/envoy/internal/buildversion.commit="+commit)
		built = append(built, outputs[0][1])
	}
	var copied []string
	for _, line := range regexp.MustCompile(`(?m)^COPY --from=build (/out/\S+) /usr/local/bin/`).FindAllSubmatch(dockerfile, -1) {
		copied = append(copied, string(line[1]))
	}
	require.ElementsMatch(t, copied, built)
}
