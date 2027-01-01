package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CONVERSATION_TREE": conversationTreeSettingReachesWhoami,
})

func conversationTreeSettingReachesWhoami(t *testing.T) {
	for _, row := range []struct {
		name      string
		overrides map[string]string
		off       bool
	}{
		{name: "unset"},
		{name: "empty", overrides: map[string]string{"DISPATCH_CONVERSATION_TREE": ""}},
		{name: "on", overrides: map[string]string{"DISPATCH_CONVERSATION_TREE": "on"}},
		{name: "off", overrides: map[string]string{"DISPATCH_CONVERSATION_TREE": "off"}, off: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := routerFor(t, resolveWith(t, row.overrides), routes.AppContextOptions{Store: storetest.Open(t)})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil), "alice@example.com"))
			if response.Code != http.StatusOK {
				t.Fatalf("GET /auth/whoami = %d: %s, want 200", response.Code, response.Body.String())
			}
			var answer map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			off, named := answer["conversation_tree_off"]
			if row.off && off != true {
				t.Errorf("GET /auth/whoami: conversation_tree_off = %v, want true: %s", off, response.Body.String())
			}
			if !row.off && named {
				t.Errorf("GET /auth/whoami: conversation_tree_off = %v, want it absent: %s", off, response.Body.String())
			}
		})
	}
	for _, value := range []string{"OFF", "Off", " off", "off ", " ", "0", "false", "no", "yes", "disabled"} {
		refusedWith(t, map[string]string{"DISPATCH_CONVERSATION_TREE": value}, `DISPATCH_CONVERSATION_TREE="`+value+`" (expected on or off)`)
	}
}
