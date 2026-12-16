package bussig_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/bussig"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The lanes' prefixes are the names the owning packages publish under: bussig cannot import
// internal/bus, which seals through it, so the Dispatch prefix is held to bus's here.
func TestEachLanePrefixIsItsPublishersName(t *testing.T) {
	t.Parallel()
	for lane, want := range map[bussig.Lane]string{
		bussig.GitHubEnvelopes: contracts.GithubTopicPrefix,
		bussig.DispatchEvents:  bus.DispatchTopicPrefix,
	} {
		if lane.Prefix != want {
			t.Errorf("lane %s has prefix %q, want its publisher's %q", lane.Name, lane.Prefix, want)
		}
	}
}

func TestAnAgentSubjectMessageIsOnTheLaneItsSourceNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		subject, data string
		lanes         []string
	}{
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"dispatch"}`, []string{"dispatch"}},
		{contracts.LegacyAgentSubject("s1"), `{"source":"github"}`, []string{"github"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"SOURCE":"github"}`, []string{"github"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"agent","Source":"dispatch"}`, []string{"dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"dispatch","source":null}`, []string{"dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"github","Source":"dispatch"}`, []string{"github", "dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"dispatch"} trailing`, []string{"dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), "\ufeff" + `{"source":"dispatch"}`, []string{"dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), "\ufeff" + `{"source":"agent"}`, nil},
		{contracts.AgentSubject("INFRA", "s1"), `{"x":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `,"source":"agent"}`, nil},
		{contracts.AgentSubject("INFRA", "s1"), `{"x":` + strings.Repeat(`{"y":`, 10001) + `"}"` + strings.Repeat("}", 10001) + `,"source":"dispatch"}`, []string{"dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"x":"a \"quoted\" } brace","source":"github"}`, []string{"github"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"agent","topic":`, []string{"github", "dispatch"}},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":"agent"}`, nil},
		{contracts.AgentSubject("INFRA", "s1"), `{"source":7}`, nil},
		{contracts.AgentSubject("INFRA", "s1"), `["dispatch"]`, nil},
		{contracts.GithubSubject("o", "r", "pr.1"), `{"source":"dispatch"}`, []string{"github"}},
		{contracts.RoleTopicPrefix + "INFRA.reviewer", `{"source":"dispatch"}`, nil},
	} {
		var got []string
		for _, lane := range bussig.LanesOf(c.subject, []byte(c.data)) {
			got = append(got, lane.Name)
		}
		if !slices.Equal(got, c.lanes) {
			t.Errorf("%s %s: lanes %v, want %v", c.subject, c.data, got, c.lanes)
		}
	}
}
