package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

func collectAddressJudgments(env settingValues, problems *settingProblems) {
	for _, name := range []string{"DISPATCH_SERVED_ORIGINS", "DISPATCH_FORMER_ORIGINS"} {
		problems.judge(env, name, "conflict", func(env settingValues) error {
			entries, _ := parseOriginList(name, env.get(name))
			if len(entries) > 0 && env.get("DISPATCH_DEV_SIGNIN") == "1" {
				return fmt.Errorf("%s must be unset with DISPATCH_DEV_SIGNIN=1, which answers every Host but DISPATCH_SERVER_URL's 421 HOST_MISMATCH, so Dispatch could serve no other address", name)
			}
			return nil
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			entries, _ := parseOriginList(name, env.get(name))
			if len(entries) == 0 {
				return nil
			}
			canonical, err := url.Parse(problems.serverURL(env))
			if err != nil || canonical.Hostname() == "" {
				return fmt.Errorf("%s: needs DISPATCH_SERVER_URL (or dispatch.serverUrl in envoy.json), the canonical origin each address is beside", name)
			}
			return compareOriginHosts(name, entries, []taken{{canonical, "DISPATCH_SERVER_URL's", "each address of Dispatch's must be on a host name of its own"}})
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			entries, _ := parseOriginList(name, env.get(name))
			for index, entry := range entries {
				var earlier []taken
				for previous, value := range entries[:index] {
					parsed, _ := url.Parse(value)
					earlier = append(earlier, taken{parsed, fmt.Sprintf("%s entry %d's", name, previous+1), "each address of Dispatch's must be on a host name of its own"})
				}
				origin, _ := url.Parse(entry)
				if err := refuseTakenHost(name, index, len(entries), origin, earlier); err != nil {
					return err
				}
			}
			return nil
		})
	}
	problems.judge(env, "DISPATCH_FORMER_ORIGINS", "conflict", func(env settingValues) error {
		former, _ := parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS"))
		if len(former) == 0 {
			return nil
		}
		served, _ := parseOriginList("DISPATCH_SERVED_ORIGINS", env.get("DISPATCH_SERVED_ORIGINS"))
		return compareOriginHosts("DISPATCH_FORMER_ORIGINS", former, addressHosts("DISPATCH_SERVED_ORIGINS", served, "each address of Dispatch's must be on a host name of its own"))
	})
	problems.judge(env, "DISPATCH_FORMER_ORIGINS", "conflict", func(env settingValues) error {
		former, _ := parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS"))
		if len(former) == 0 {
			return nil
		}
		proofs, _ := proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS"))
		return compareOriginHosts("DISPATCH_FORMER_ORIGINS", former, proofHosts(proofs, "a former address passes no proof check"))
	})
	problems.judge(env, conversationFrameSetting, "conflict", func(env settingValues) error {
		frames, _ := parseConversationFrameOrigins(env.get(conversationFrameSetting))
		if len(frames) == 0 {
			return nil
		}
		canonical, err := url.Parse(problems.serverURL(env))
		if err != nil || canonical.Hostname() == "" {
			return nil
		}
		return compareOriginHosts(conversationFrameSetting, frames, []taken{{canonical, "DISPATCH_SERVER_URL's", "the setting names other sites, and a page of Dispatch's own needs no setting to frame one"}})
	})
	for _, name := range []string{"DISPATCH_SERVED_ORIGINS", "DISPATCH_FORMER_ORIGINS", "DISPATCH_PROOF_ORIGINS"} {
		problems.judge(env, conversationFrameSetting, "conflict", func(env settingValues) error {
			frames, _ := parseConversationFrameOrigins(env.get(conversationFrameSetting))
			if len(frames) == 0 {
				return nil
			}
			const why = "the setting names other sites, and a page of Dispatch's own needs no setting to frame one"
			if name == "DISPATCH_PROOF_ORIGINS" {
				proofs, _ := proofOriginEntries(env.get(name))
				return compareOriginHosts(conversationFrameSetting, frames, proofHosts(proofs, why))
			}
			entries, _ := parseOriginList(name, env.get(name))
			return compareOriginHosts(conversationFrameSetting, frames, addressHosts(name, entries, why))
		})
	}
	problems.judge(env, "DISPATCH_SERVER_URL", "invalid", func(env settingValues) error {
		_, set := env.lookup("DISPATCH_SERVER_URL")
		if !set && env.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		_, err := routes.DevSignInOrigin(problems.serverURL(env))
		if err == nil || set && env.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		return err
	})
}

func addressHosts(name string, entries []string, why string) []taken {
	var hosts []taken
	for index, entry := range entries {
		parsed, err := url.Parse(strings.TrimSpace(entry))
		if err == nil {
			hosts = append(hosts, taken{parsed, fmt.Sprintf("%s entry %d's", name, index+1), why})
		}
	}
	return hosts
}

func proofHosts(origins []string, why string) []taken {
	var hosts []taken
	for _, origin := range origins {
		parsed, err := url.Parse(origin)
		if err == nil {
			hosts = append(hosts, taken{parsed, "that of the proof origin " + origin, why})
		}
	}
	return hosts
}

func compareOriginHosts(name string, entries []string, hosts []taken) error {
	for index, entry := range entries {
		origin, err := url.Parse(entry)
		if err != nil {
			continue
		}
		if err := refuseTakenHost(name, index, len(entries), origin, hosts); err != nil {
			return err
		}
	}
	return nil
}
