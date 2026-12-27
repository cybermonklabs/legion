//go:build aws_scenario

package aws_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *scenarioRig) publicExecutorRequests(t *testing.T) []native.RoleExecuteRequest {
	t.Helper()
	var requests []native.RoleExecuteRequest
	for _, line := range strings.Split(logsOf(r.publicNats), "\n") {
		if !strings.HasPrefix(line, `{"executorSubject"`) {
			continue
		}
		var publication struct {
			Subject string `json:"executorSubject"`
			Payload string `json:"payload"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &publication))
		require.Equal(t, native.RoleExecuteSubject, publication.Subject)
		payload := publication.Payload
		if strings.HasPrefix(payload, "NATS/1.0") {
			_, body, found := strings.Cut(payload, "\r\n\r\n")
			require.True(t, found, payload)
			payload = body
		}
		request, err := native.DecodeRoleExecuteRequest([]byte(payload))
		require.NoError(t, err, payload)
		requests = append(requests, request)
	}
	return requests
}
