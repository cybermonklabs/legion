package barrierread

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

// Each read takes the file of a hub that names itself as it takes the same file without the name. The
// hub's pods carry the deny digest of the render before the component writes the name into it, so the
// barrier read finds its pods on the file only where the name leaves that digest as it was.
func TestFileEntryChangesNoAnswerOfTheReads(t *testing.T) {
	named := func(t *testing.T, text string) string {
		t.Helper()
		file, err := natslayout.WithFileEntry("example-nats-config", []byte(text))
		require.NoError(t, err)
		return string(file)
	}
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			text := stepRender(t)
			result, err := both[name](newRolledStack(t, named(t, text), text, mainRender(t)))
			requirePassed(t, result, err)

			result, err = both[name](newStack(t, text, mainRender(t)))
			requirePassed(t, result, err)
			entry, err := natslayout.FileEntryOf([]byte(named(t, text)))
			require.NoError(t, err)
			for _, metadata := range []string{`{"envoy-file": "example-nats-config"}`, `{"region": "` + entry + `"}`} {
				_, err := both[name](newRolledStack(t, text+"server_metadata: "+metadata+"\n", text, mainRender(t)))
				require.Error(t, err, metadata)
			}
		})
	}
}
