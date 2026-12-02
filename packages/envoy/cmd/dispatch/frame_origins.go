package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/weborigin"
)

// conversationFrameSetting names the sites that may frame an issue's conversation page
// (routes.AppContextOptions.ConversationFrameOrigins); every other page refuses every frame.
const conversationFrameSetting = "DISPATCH_CONVERSATION_FRAME_ORIGINS"

// parseConversationFrameOrigins reads value, DISPATCH_CONVERSATION_FRAME_ORIGINS, as
// parseOriginList reads a list of origins (each entry trimmed and weborigin.Parse's, so no path,
// user, query, fragment or wildcard, an empty entry refused, each named by its position), and
// refuses an entry that is not https: a page served over plain HTTP can be changed by anyone on its
// path, so it may frame no page of Dispatch's. nil for none, which leaves the conversation page
// with no frame protection. Its hosts beside Dispatch's own addresses are
// checkConversationFrameOrigins'.
func parseConversationFrameOrigins(value string) ([]string, error) {
	origins, err := parseOriginList(conversationFrameSetting, value)
	if err != nil {
		return nil, err
	}
	for index, origin := range origins {
		if !strings.HasPrefix(origin, "https://") {
			return nil, fmt.Errorf("%s entry %d of %d: %s is not an https origin, and a page served over plain HTTP may frame no page of Dispatch's", conversationFrameSetting, index+1, len(origins), origin)
		}
	}
	return origins, nil
}

// checkConversationFrameOrigins refuses an entry of boot's DISPATCH_CONVERSATION_FRAME_ORIGINS on the
// host name of one of Dispatch's own addresses: serverURL (DISPATCH_SERVER_URL, or
// dispatch.serverUrl in envoy.json), a served or a former address, or a DISPATCH_PROOF_ORIGINS
// entry. The names are compared as checkServedOrigins compares them, at any port
// (weborigin.SameHostName): a browser keeps one host name's cookies for every port of it, so a page
// on Dispatch's host name at another port is Dispatch's, not one of the other sites the setting is
// for, and a frame of Dispatch inside Dispatch needs no setting. An empty list passes.
//
// Main checks it once the canonical origin resolves, after checkServedOrigins (checkAddresses).
func checkConversationFrameOrigins(boot bootConfig, serverURL string) error {
	if len(boot.ConversationFrameOrigins) == 0 {
		return nil
	}
	type address struct {
		origin *url.URL
		whose  string
	}
	var own []address
	if canonical, err := url.Parse(serverURL); err == nil && canonical.Hostname() != "" {
		own = append(own, address{canonical, "DISPATCH_SERVER_URL's"})
	}
	for _, list := range []struct {
		name    string
		entries []string
	}{{"DISPATCH_SERVED_ORIGINS", boot.ServedOrigins}, {"DISPATCH_FORMER_ORIGINS", boot.FormerOrigins}, {"DISPATCH_PROOF_ORIGINS", boot.ProofOrigins}} {
		for index, entry := range list.entries {
			// Each entry is an origin its own parse returned (parseOriginList, proofOriginEntries).
			parsed, _ := url.Parse(entry)
			own = append(own, address{parsed, fmt.Sprintf("%s entry %d's", list.name, index+1)})
		}
	}
	for index, entry := range boot.ConversationFrameOrigins {
		origin, _ := url.Parse(entry)
		for _, address := range own {
			if weborigin.SameHostName(origin, address.origin) {
				return fmt.Errorf("%s entry %d of %d: its host name %s is %s; the setting names other sites, and a page of Dispatch's own needs no setting to frame one", conversationFrameSetting, index+1, len(boot.ConversationFrameOrigins), origin.Hostname(), address.whose)
			}
		}
	}
	return nil
}

// checkAddresses is what main checks of boot's addresses once serverURL, the canonical origin,
// resolves: the served and the former addresses beside it (checkServedOrigins), then the sites that
// may frame the conversation page beside those (checkConversationFrameOrigins). rebuild-refs reads
// no frame setting and checks the first alone (rebuildRefsOrigins).
func checkAddresses(boot bootConfig, serverURL string) error {
	if err := checkServedOrigins(boot, serverURL); err != nil {
		return err
	}
	return checkConversationFrameOrigins(boot, serverURL)
}
