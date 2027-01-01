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
	t.Parallel()
	named := func(t *testing.T, text string) string {
		t.Helper()
		file, err := natslayout.WithFileEntry(hubConfigMap, []byte(text))
		require.NoError(t, err)
		return string(file)
	}
	level := hubAuthorization(t)
	level.LoginLevel = new(hubLevel)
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
			level := `server_metadata: {` + levelMark(hubLevel)
			require.Equal(t, 1, strings.Count(stepRender(t), level))
			_, err := both[name](newRolledStack(t, strings.Replace(stepRender(t), level, level+", "+beside, 1), stepRender(t), mainRender(t)))
			require.ErrorContains(t, err, "server_metadata", name)
		}
	}
}

// A hub with accounts and no level names its file too. Where the hub runs such a file, the expected
// render is one, or both are, each read answers as it does for the same files without the name: the
// barrier read refuses the hub's file, and the step read the expected render.
func TestFileEntryOfAFileWithAccountsAndNoLevel(t *testing.T) {
	t.Parallel()
	named := func(text string) string {
		file, err := natslayout.WithFileEntry(hubConfigMap, []byte(text))
		require.NoError(t, err)
		return string(file)
	}
	noLevel, level := stepRenderAt(t, nil), stepRender(t)
	for _, row := range []struct {
		name, live, expected string
		rules                map[string]Rule
	}{
		{"both", noLevel, noLevel, map[string]Rule{"barrier-read": RuleAuthConfBelowLevel, "step-read": RuleExpectedRenderBelowLevel}},
		{"the hub runs it", noLevel, level, map[string]Rule{"barrier-read": RuleAuthConfBelowLevel}},
		{"the expected render is one", level, noLevel, map[string]Rule{"step-read": RuleExpectedRenderBelowLevel}},
	} {
		for _, name := range sortedRows(both) {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				for _, live := range []string{row.live, named(row.live)} {
					for _, expected := range []string{row.expected, named(row.expected)} {
						s := newRolledStack(t, live, row.live, mainRender(t))
						require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(expected), 0o600))
						result, err := both[name](s)
						rule, refused := row.rules[name]
						if !refused {
							requirePassed(t, result, err)
							continue
						}
						var refusal *Refusal
						require.ErrorAs(t, err, &refusal)
						require.Equal(t, rule, refusal.Rule)
					}
				}
			})
		}
	}
}
