package main

import (
	"fmt"
	"net/url"
	"strings"
)

const conversationFrameSetting = "DISPATCH_CONVERSATION_FRAME_ORIGINS"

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

func checkConversationFrameOrigins(boot bootConfig, serverURL string) error {
	if len(boot.ConversationFrameOrigins) == 0 {
		return nil
	}
	const otherSites = "the setting names other sites, and a page of Dispatch's own needs no setting to frame one"
	var own []taken
	if canonical, err := url.Parse(serverURL); err == nil && canonical.Hostname() != "" {
		own = append(own, taken{canonical, "DISPATCH_SERVER_URL's", otherSites})
	}
	for _, list := range []struct {
		name    string
		entries []string
	}{{"DISPATCH_SERVED_ORIGINS", boot.ServedOrigins}, {"DISPATCH_FORMER_ORIGINS", boot.FormerOrigins}} {
		for index, entry := range list.entries {
			parsed, _ := url.Parse(entry)
			own = append(own, taken{parsed, fmt.Sprintf("%s entry %d's", list.name, index+1), otherSites})
		}
	}
	for _, origin := range proofOrigins(serverURL, boot.ProofOrigins)[1:] {
		parsed, _ := url.Parse(origin)
		own = append(own, taken{parsed, "that of the proof origin " + origin, otherSites})
	}
	for index, entry := range boot.ConversationFrameOrigins {
		origin, _ := url.Parse(entry)
		if err := refuseTakenHost(conversationFrameSetting, index, len(boot.ConversationFrameOrigins), origin, own); err != nil {
			return err
		}
	}
	return nil
}

func checkAddresses(boot bootConfig, serverURL string) error {
	if err := checkServedOrigins(boot, serverURL); err != nil {
		return err
	}
	return checkConversationFrameOrigins(boot, serverURL)
}
