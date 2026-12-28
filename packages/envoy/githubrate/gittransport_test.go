package githubrate

import "testing"

func TestGitTransportRefusalInReadsGitsOwnWordsForA429(t *testing.T) {
	t.Parallel()
	const widgets = "https://github.com/acme/widgets.git/"
	for _, tc := range []struct {
		line, named string
		refused     bool
	}{
		{line: "fatal: unable to access '" + widgets + "': The requested URL returned error: 429", named: widgets, refused: true},
		{line: "error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429", refused: true},
		{line: "warning: rate limited, waiting 1 seconds before retry", refused: true},
		{line: "error: rate limited by '" + widgets + "', please try again in 1 seconds", named: widgets, refused: true},
		{line: "fatal: unable to access 'https://git-cache.example.test/acme/widgets.git/': The requested URL returned error: 429",
			named: "https://git-cache.example.test/acme/widgets.git/", refused: true},
		{line: "error: The requested URL returned error: 429"},
		{line: "fatal: unable to access '" + widgets + "': The requested URL returned error: 403"},
		{line: "error: RPC failed; HTTP 4290 curl 22"},
		{line: "remote: fatal: unable to access '" + widgets + "': The requested URL returned error: 429"},
		{line: "+fatal: unable to access '" + widgets + "': The requested URL returned error: 429"},
	} {
		if named, refused := GitTransportRefusalIn([]byte(tc.line)); named != tc.named || refused != tc.refused {
			t.Errorf("GitTransportRefusalIn(%q) = %q, %t; want %q, %t", tc.line, named, refused, tc.named, tc.refused)
		}
	}
}
