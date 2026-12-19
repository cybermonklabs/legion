package oauthwire_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/projectkeys"
)

// TestJoinProjectsRoundTrips: the stored and the wire spelling of a list parses back to the very
// list, and no list is the empty string.
func TestJoinProjectsRoundTrips(t *testing.T) {
	for _, list := range [][]string{nil, {"PRIV"}, {"A1", "PRIV", "PUB"}} {
		joined := oauthwire.JoinProjects(list)
		back, err := projectkeys.Parse(joined)
		if err != nil || !reflect.DeepEqual(back, list) {
			t.Errorf("projectkeys.Parse(JoinProjects(%v)) = %v, %v; want the same list", list, back, err)
		}
	}
	if joined := oauthwire.JoinProjects(nil); joined != "" {
		t.Errorf("JoinProjects(nil) = %q, want the empty string", joined)
	}
	if joined := oauthwire.JoinProjects([]string{"PRIV", "PUB"}); joined != "PRIV PUB" {
		t.Errorf("JoinProjects(PRIV, PUB) = %q, want \"PRIV PUB\"", joined)
	}
}
