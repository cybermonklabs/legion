//go:build natslive

package gcp_test

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestClusteredNatsHubListenerAnswersLivez(t *testing.T) {
	t.Parallel()
	binary := buildLiveListener(t)
	_, natsURL := testnats.Start(t)
	process, port := startLiveListener(t, "the listener", binary, natsURL)

	answers := 0
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	status, body := liveListenerAnswer(t, addr, "/livez", clusteredHubListenerLiveHost)
	answers++

	require.Equal(t, 1, answers, "one answer was read from /livez")
	require.Less(t, status, http.StatusBadRequest,
		"GET /livez answered %d: %s\n%s", status, strings.TrimSpace(body), process.Output.String())
	t.Logf("%d answer(s) read; GET /livez at %s: %d %s", answers, addr, status, strings.TrimSpace(body))
}
