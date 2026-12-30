package core_test

// Throwaway generator (bdlc-y12, row 14726): writes default-render-main.golden as
// TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads defines it. Deleted after use.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestBdlcRegenDefaultRenderMain(t *testing.T) {
	if os.Getenv("BDLC_REGEN") != "1" {
		t.Skip("BDLC_REGEN unset")
	}
	a := defaultRenderInput(t)
	text, err := a.Render(hubHeader)
	require.NoError(t, err)
	out := text
	for _, barrier := range []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier} {
		out = strings.ReplaceAll(out, `, "`+barrier+`"`, "")
	}
	reads := `, "` + strings.Join(controlReads, `", "`) + `"]`
	replies := `, "` + natsgrant.DispatchReplyPrefix("example-dispatch") + `.>"`
	require.Equal(t, 1, strings.Count(out, reads))
	require.Equal(t, 1, strings.Count(out, replies))
	out = strings.Replace(strings.NewReplacer(reads, "]", replies, "").Replace(out), "  timeout: 2\n", "", 1)
	require.NoError(t, os.WriteFile(filepath.Join("testdata", defaultRenderGolden), []byte(out), 0o644))
}
