package core_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// Each read of a hub's file answers for a file with an envoy-file entry as it answers for the same file
// without one.
func TestFileEntryChangesNoReadOfTheFile(t *testing.T) {
	t.Parallel()
	files, err := os.ReadDir("testdata")
	require.NoError(t, err)
	read := 0
	for _, file := range files {
		if !strings.HasPrefix(file.Name(), "authorization-") {
			continue
		}
		read++
		t.Run(file.Name(), func(t *testing.T) {
			t.Parallel()
			text := []byte(golden(t, file.Name()))
			named, err := natslayout.WithFileEntry("example-config", text)
			require.NoError(t, err)

			users, err := core.ConfUsers(text)
			require.NoError(t, err)
			namedUsers, err := core.ConfUsers(named)
			require.NoError(t, err)
			require.Equal(t, users, namedUsers)

			level, set, err := core.LoginLevelOf(text)
			namedLevel, namedSet, namedErr := core.LoginLevelOf(named)
			require.Equal(t, err, namedErr)
			require.Equal(t, level, namedLevel)
			require.Equal(t, set, namedSet)
		})
	}
	require.Positive(t, read)
}

// The reads take no other entry beside the level, and no envoy-file that is not a name and a hash. A
// file whose entry is alone in an auth.conf with a mark of a level reports no level.
func TestFileEntryOfAnotherFormIsRefusedByEachReadOfTheFile(t *testing.T) {
	t.Parallel()
	const hash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	const levelEntry = `"envoy-login-level": "1"`
	for _, row := range []struct{ name, entry, says string }{
		{"another name", `"region": "example-config ` + hash + `"`, "the key region"},
		{"no name", `"envoy-file": "` + hash + `"`, "envoy-file"},
		{"no hash", `"envoy-file": "example-config"`, "envoy-file"},
		{"a short hash", `"envoy-file": "example-config ` + hash[1:] + `"`, "envoy-file"},
		{"a hash in capitals", `"envoy-file": "example-config ` + strings.ToUpper(hash) + `"`, "envoy-file"},
		{"a name in capitals", `"envoy-file": "Example-Config ` + hash + `"`, "envoy-file"},
		{"no text", `"envoy-file": 1`, "envoy-file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			leveled := golden(t, "authorization-login-level-1.golden")
			for _, text := range []string{
				replacedOnce(t, leveled, levelEntry, levelEntry+", "+row.entry),
				golden(t, "authorization-containment.golden") + "server_metadata: {" + row.entry + "}\n",
			} {
				_, err := core.ConfUsers([]byte(text))
				require.ErrorContains(t, err, row.says)
				_, set, err := core.LoginLevelOf([]byte(text))
				require.ErrorContains(t, err, row.says)
				require.False(t, set)
			}
		})
	}
	t.Run("in place of the level", func(t *testing.T) {
		t.Parallel()
		text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), levelEntry, `"envoy-file": "example-config `+hash+`"`)
		_, set, err := core.LoginLevelOf([]byte(text))
		require.ErrorContains(t, err, "reports no level")
		require.False(t, set)
	})
}

// The reported level is a mark by itself: a file that lost the level's queue and its name in auth_users
// is refused with an envoy-file entry as it is without one.
func TestFileEntryHidesNoReportedLevel(t *testing.T) {
	t.Parallel()
	text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), "$SYS.REQ.USER.AUTH envoy-auth-1", "$SYS.REQ.USER.AUTH")
	text = replacedOnce(t, text, `, "envoy-login-level-1"]`, "]")
	named, err := natslayout.WithFileEntry("example-config", []byte(text))
	require.NoError(t, err)
	require.Contains(t, string(named), `"envoy-login-level": "1", "envoy-file"`)
	for _, file := range [][]byte{[]byte(text), named} {
		_, set, err := core.LoginLevelOf(file)
		require.ErrorContains(t, err, "server_metadata reports login level 1")
		require.False(t, set)
	}
}
