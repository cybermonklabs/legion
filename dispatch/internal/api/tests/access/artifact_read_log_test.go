//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestTheLogNamesThePartsOfAnArtifactThatWereAskedFor(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	document := apitest.CreateInteractionIssue(t, handler, "LOGGED", "Read in parts", "The spec.\n").PrimaryArtifactID
	for _, read := range []struct{ query, shape string }{
		{"", ""},
		{"?include=text", "include=text"},
		{"?include=text,blocks&version=1", "include=blocks,text;version=set"},
	} {
		before := len(apitest.AccessLines(t, logged))
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document+read.query, nil, "alice")
		apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), "method=GET", "route=/api/v2/artifacts/{id}", "read_shape="+read.shape, "caller=alice")
	}
}
