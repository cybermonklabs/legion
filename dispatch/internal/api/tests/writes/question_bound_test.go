//go:build testhooks

package writes_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestAQuestionWhoseOptionsAlonePassTheWordingBoundIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	call := rig.MakeCall(t, rig.Class(t, "person-broker"), "dispatch_ask", map[string]any{
		"issue": apitest.WriteIssueTitled, "question": "Which way?",
		"options": []any{map[string]any{"label": "This way", "description": strings.Repeat("x", contracts.DispatchEventBodyMax)}},
	}, nil)
	apitest.RequireCall(t, "a question with options past the bound", call, apitest.CallRefused("CAP_EXCEEDED"))
}
