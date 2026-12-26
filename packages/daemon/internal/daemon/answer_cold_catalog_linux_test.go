//go:build cold_catalog && linux

package daemon

import (
	"net"
	"testing"
	"time"
)

// TestAColdAnswerFallsBackWithModelCatalogHostsBlocked runs the real daemon/Oh My Pi
// transport failure matrix with its fresh test homes and local model servers. The whole
// test binary runs in a new network namespace with only loopback, so neither discovery
// at startup nor a fallback can rely on external catalog data. The same binary outside
// the namespace is the control: the test must refuse to run on an unisolated network.
func TestAColdAnswerFallsBackWithModelCatalogHostsBlocked(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	loopbackUp := 0
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue // Linux may create a disabled sit0 fallback tunnel in a new namespace.
		}
		if iface.Flags&net.FlagLoopback == 0 {
			t.Fatalf("cold catalog proof requires loopback as its only up interface; %s is up", iface.Name)
		}
		loopbackUp++
	}
	if loopbackUp != 1 {
		t.Fatalf("cold catalog proof requires one up loopback interface; got %d", loopbackUp)
	}
	// There are two built-in discovery endpoints on loopback. Neither is one of the
	// fixture providers; fail before the answer starts if either could supply models.
	for _, catalog := range []string{"127.0.0.1:11434", "127.0.0.1:1234"} {
		if conn, err := net.DialTimeout("tcp", catalog, time.Second); err == nil {
			_ = conn.Close()
			t.Fatalf("local model catalog %s is reachable in the cold catalog namespace", catalog)
		}
	}
	// At the Oh My Pi pin, models.dev discovery uses catalog.stencil.so. Built-in
	// ZenMux and Command Code discovery can use zenmux.ai and api.commandcode.ai;
	// Cline Pass can use openrouter.ai and api.cline.bot when it has a key. Default
	// OpenAI and Anthropic catalogs use api.openai.com and api.anthropic.com; in
	// this fixture those providers are configured with local routes. All external
	// interfaces are absent regardless of provider configuration or proxy settings.
	t.Log("loopback-only namespace: catalog.stencil.so, zenmux.ai, api.commandcode.ai, openrouter.ai, api.cline.bot, api.openai.com and api.anthropic.com have no external route; both local catalog ports refused")
	t.Run("transport_failover", TestAnAnswerUsesTheNextModelAfterAProviderFailureAndPostsItsReply)
}
