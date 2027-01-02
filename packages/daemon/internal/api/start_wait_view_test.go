package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestStartWaitViewUnmarshalsABareRole(t *testing.T) {
	t.Parallel()
	var v StartWaitView
	if err := json.Unmarshal([]byte(`"implementer"`), &v); err != nil {
		t.Fatalf("decode a bare role: %v", err)
	}
	if v.Role != claim.RoleImplementer || v.Token != "" {
		t.Errorf("a bare role decodes to %+v, want the implementer with no token", v)
	}
}
