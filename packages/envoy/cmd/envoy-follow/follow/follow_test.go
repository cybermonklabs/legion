package follow

import (
	"strings"
	"testing"
	_ "unsafe"
)

//go:linkname buildCommit github.com/sjawhar/envoy/internal/buildversion.commit
var buildCommit string

// Not parallel: it sets the commit of the whole process.
func TestPresence_NamesTheCommitThatTheConnectionNames(t *testing.T) {
	was := buildCommit
	defer func() { buildCommit = was }()
	buildCommit = strings.Repeat("c", 40)
	if got, want := presence().PluginVersion, "legion@"+buildCommit; got != want {
		t.Errorf("the command names the build %q to Envoy, and %q on its connection", got, want)
	}
	buildCommit = ""
	if presence().PluginVersion == "" {
		t.Error("a build without a commit names no build to Envoy")
	}
}
