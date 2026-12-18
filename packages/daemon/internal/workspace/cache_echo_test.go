package workspace

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/oauth2call/oauth2calltest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// echoedCacheToken is the bearer of the cases whose stand-in at the repository cache's address
// writes it back into what it streams. It holds oauth2calltest.Token, the made-up credential the
// check's markers name, so what StreamCache leaves of it shows in the output a case captures.
const echoedCacheToken = "cache-" + oauth2calltest.Token + "-7f3a9c2e"

// A stand-in at the repository cache's address holds the bearer the /tar request carried, and can
// write it into what it streams: the name of a tar entry, which unpackEntry refuses naming it -
// one that leaves the clone's git directory, one that is neither a regular file nor a directory,
// one that is no ref or pack (the Authorization header whole, or the token alone) - or fails to
// write naming it - one whose body is cut short, one a directory of its name stands in place of -
// and a ref, which fsck names when the history is not whole. StreamCache's error holds no run of
// the token. The controls: each still names what failed, with the token's place redacted.
// Captures workspace.cache-echo/<case>.
func TestACacheThatEchoesItsTokenIntoWhatItStreamsPrintsNoneOfIt(t *testing.T) {
	const ref = "refs/heads/" + echoedCacheToken
	for _, tc := range []struct {
		name string
		body func(t *testing.T) []byte
		says string
	}{
		{"outside", func(t *testing.T) []byte { return tarOf(t, [2]string{"../" + echoedCacheToken, "escaped\n"}) },
			`the repository cache's tar holds "../[redacted]", which is not a path inside the clone's git directory`},
		{"link", func(t *testing.T) []byte { return tarOf(t, [2]string{ref + "@"}) },
			`the repository cache's tar holds "refs/heads/[redacted]", which is neither a regular file nor a directory`},
		{"bearer", func(t *testing.T) []byte { return tarOf(t, [2]string{"Bearer " + echoedCacheToken, "x"}) },
			`the repository cache's tar holds "Bearer [redacted]", which is not one of a repository's refs or packs`},
		{"bare", func(t *testing.T) []byte { return tarOf(t, [2]string{echoedCacheToken, "x"}) },
			`the repository cache's tar holds "[redacted]", which is not one of a repository's refs or packs`},
		{"cut", func(t *testing.T) []byte {
			// One header block and the first 100 bytes of the entry's 1 KiB body.
			return tarOf(t, [2]string{ref, strings.Repeat("x", 1024)})[:512+100]
		}, "read refs/heads/[redacted] from the repository cache's tar: unexpected EOF"},
		{"directory", func(t *testing.T) []byte { return tarOf(t, [2]string{ref + "/"}, [2]string{ref, "x"}) },
			"write refs/heads/[redacted] from the repository cache's tar: open: is a directory"},
		{"fsck", func(t *testing.T) []byte {
			return tarOf(t, [2]string{"HEAD", "ref: refs/heads/main\n"}, [2]string{ref, "0123456789abcdef0123456789abcdef01234567\n"})
		}, "the repository cache's history is not whole: command failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := CacheStream{
				Repo: ghrepo.MustParse("acme/widgets"), URL: (&fakeCache{body: tc.body(t), token: echoedCacheToken}).serve(t),
				Token: echoedCacheToken, Log: func(string) {}, Clock: newTestClock(),
			}
			_, err := StreamCache(context.Background(), newLocalRunner(t), stream, filepath.Join(t.TempDir(), "widgets.git"))
			said := ""
			if err != nil {
				said = err.Error()
			}
			oauth2calltest.RequireNoPiece(t, "workspace.cache-echo/"+tc.name, said, echoedCacheToken)
			if !strings.Contains(said, tc.says) {
				t.Errorf("StreamCache = %v, want the cache refused naming %q", err, tc.says)
			}
			if tc.name == "fsck" && !strings.Contains(said, "error: refs/heads/[redacted]: invalid sha1 pointer") {
				t.Errorf("StreamCache = %v, want fsck's line naming the ref with the token's place redacted", err)
			}
		})
	}
}
