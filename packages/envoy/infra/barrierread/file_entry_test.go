package barrierread

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// Each read takes a hub's file that names itself as it takes the same file without the name, in the
// ConfigMap and in the file of the expected render, with accounts and without them. The hub's pods
// carry the deny digest of the render before the component writes the name into it, so the barrier
// read finds its pods on the file only where the name leaves that digest as it was.
func TestFileEntryChangesNoAnswerOfTheReads(t *testing.T) {
	named := func(t *testing.T, text string) string {
		t.Helper()
		file, err := natslayout.WithFileEntry(hubConfigMap, []byte(text))
		require.NoError(t, err)
		return string(file)
	}
	level := hubAuthorization(t)
	level.LoginLevel = new(1)
	for text, plain := range map[string]string{"a level": render(t, level), "accounts and a level": stepRender(t)} {
		for _, name := range sortedRows(both) {
			t.Run(name+" of "+text, func(t *testing.T) {
				for _, live := range []string{plain, named(t, plain)} {
					for _, expected := range []string{plain, named(t, plain)} {
						s := newRolledStack(t, live, plain, mainRender(t))
						require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(expected), 0o600))
						result, err := both[name](s)
						requirePassed(t, result, err)
					}
				}
			})
		}
	}
	entry, err := natslayout.FileEntryOf([]byte(named(t, stepRender(t))))
	require.NoError(t, err)
	for _, name := range sortedRows(both) {
		for _, beside := range []string{`"envoy-file": "example-nats-config"`, `"region": "` + entry + `"`} {
			const level = `server_metadata: {"envoy-login-level": "1"`
			require.Equal(t, 1, strings.Count(stepRender(t), level))
			_, err := both[name](newRolledStack(t, strings.Replace(stepRender(t), level, level+", "+beside, 1), stepRender(t), mainRender(t)))
			require.ErrorContains(t, err, "server_metadata", name)
		}
	}
}
