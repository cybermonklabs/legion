//go:build unix

package natscallout

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natslayout"
)

// longestBuild is the longest build that follows a connection's name.
const longestBuild = " legion@0123456789abcdef0123456789abcdef01234567"

// A NATS server lists each auth process with the setting that it runs with, so a deploy can compare
// what the running processes have. With no setting, the name is one that a census of the server's
// connections may print: at most 256 characters, each a letter, a digit, a space or one of ._-/@+$=.
func TestTheServerListsAnAuthProcessWithItsSettings(t *testing.T) {
	t.Parallel()
	there, back := momentAt(time.Now().Add(time.Hour)), momentAt(time.Now().Add(2*time.Hour))
	moments := func(marks ...string) []string {
		words := []string{natslayout.KindSession}
		for i, kind := range changingWords(t, "session") {
			if kind != natslayout.KindSession {
				words = append(words, kind+marks[i%len(marks)])
			}
		}
		return words
	}
	for _, row := range []struct {
		name  string
		words []string
	}{
		{"no kind", nil},
		{"each kind at a moment", moments("@" + there)},
		{"each kind until a moment", moments("@until:" + back)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			server, url := testnats.StartWithCalloutServer(t, keys)
			setting := changed(t, row.words...)
			startService(t, url, keys, Deps{Introspect: introspector(), Changed: setting}, Decide)
			var names []string
			for _, connection := range server.Connections(t) {
				if strings.HasPrefix(connection.Name, connectionName+" ") {
					names = append(names, connection.Name)
				}
			}
			require.Len(t, names, 1)
			name := names[0]
			kinds, shown, err := natslayout.ParseKindsWord(name)
			require.NoError(t, err)
			require.True(t, shown)
			require.ElementsMatch(t, row.words, strings.Fields(kinds.String()))
			offers, err := natslayout.ParseNativeWord(name)
			require.NoError(t, err)
			require.False(t, offers)
			if row.words == nil {
				require.Regexp(t, `^[A-Za-z0-9 ._/@+$=-]{1,256}$`, strings.TrimSuffix(name, longestBuild)+longestBuild)
			}
		})
	}
}
