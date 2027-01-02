package signinlog_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
)

func TestALineKeepsItsMembersNames(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		line signinlog.Line
		want string
	}{
		"let in": {
			signinlog.Line{At: 1767225600123, Program: "cipher", Release: "legion@0123", Hub: "native", Connection: "UCONNECTION", Server: "NSERVER",
				Kind: "session", Name: "session/ses_a", User: "service", Answer: signinlog.Yes, Unread: "ends", Account: "SESSION", Rights: "01", Labels: "23",
				Person: "p_385493f40fefe5cb", MemberKind: "full", Reason: "yes",
				Path: "native", Link: "envoy-path:45", List: "envoy-list:67", Lasts: 600, Level: 1, Took: 7},
			`{"at_ms":1767225600123,"program":"cipher","release":"legion@0123","hub":"native","connection":"UCONNECTION","server":"NSERVER",
				"kind":"session","name":"session/ses_a","user":"service","person":"p_385493f40fefe5cb","member_kind":"full","reason":"yes","answer":"yes","unread":"ends","account":"SESSION","rights":"01","labels":"23",
				"path":"native","link":"envoy-path:45","list":"envoy-list:67","lasts_s":600,"level":1,"took_ms":7}`,
		},
		"refused": {
			signinlog.Line{At: 1, Program: "cipher", Connection: "UCONNECTION", Server: "NSERVER", Kind: "none", Person: "none", MemberKind: "unknown", Reason: "budget", Answer: "budget", Undecided: true},
			`{"at_ms":1,"program":"cipher","connection":"UCONNECTION","server":"NSERVER","kind":"none","person":"none","member_kind":"unknown","reason":"budget","answer":"budget","undecided":true,"level":0,"took_ms":0}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			written, err := json.Marshal(row.line)
			require.NoError(t, err)
			require.JSONEq(t, row.want, string(written))
			require.NotContains(t, string(written), "ada@example.com")
			var read signinlog.Line
			require.NoError(t, json.Unmarshal(written, &read))
			require.Equal(t, row.line, read)
		})
	}
}
