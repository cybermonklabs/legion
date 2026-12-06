package config

import (
	"strconv"
	"strings"
	"testing"
)

// TestTheSessionPreserveServicesSetting pins BROKER_SESSION_PRESERVE_SERVICES at load:
// whitespace-separated service-name patterns, each holding {key} once, read into
// Config.SessionPreserveServices, which matches a service a pattern makes of a project's key in
// lower case and reads that one project back out of it. A service a pattern matches with no
// project key in {key}'s place, or that two patterns read as two projects' services, is matched
// with no project, which the release reads as a service it releases nothing to; two patterns that
// read one service as the same project answer that project. Unset or blank, no service is matched.
// A pattern with no {key}, with two, with a character a service name cannot hold, or one too long
// for the longest key refuses the configuration, naming the setting and the pattern: the grammar
// is the service name's (record.ValidService), not a namespace's, so a pattern opening with a
// hyphen loads.
func TestTheSessionPreserveServicesSetting(t *testing.T) {
	t.Parallel()
	for _, unset := range []string{"", " \n\t"} {
		e := validEnv()
		if unset != "" {
			e["BROKER_SESSION_PRESERVE_SERVICES"] = unset
		}
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load with the setting %q: %v", unset, err)
		}
		if !cfg.SessionPreserveServices.Empty() {
			t.Fatalf("BROKER_SESSION_PRESERVE_SERVICES = %q names a service; want none", unset)
		}
		if project, matched := cfg.SessionPreserveServices.Match("legion-acme-session-preserve"); matched || project != "" {
			t.Fatalf("with BROKER_SESSION_PRESERVE_SERVICES = %q, legion-acme-session-preserve matched (%q, %t); want no service matched", unset, project, matched)
		}
	}

	// match is one service and what Match answers for it.
	type match struct {
		service, project string
		matched          bool
	}
	for _, c := range []struct {
		name, setting string
		rows          []match
	}{
		{"the deployment's pattern", " legion-{key}-session-preserve\n", []match{
			{"legion-acme-session-preserve", "ACME", true},
			{"legion-a1-session-preserve", "A1", true},
			{"legion-abcdefghij-session-preserve", "ABCDEFGHIJ", true},
			{"legion--session-preserve", "", true},
			{"legion-a-session-preserve", "", true},
			{"legion-1acme-session-preserve", "", true},
			{"legion-acme-other-session-preserve", "", true},
			{"legion-abcdefghijk-session-preserve", "", true},
			{"legion-acme-daemon", "", false},
			{"legion-acme-session-preserved", "", false},
			{"legion-daemon", "", false},
		}},
		{"two patterns reading one service as two projects", "preserve-{key} preserve-a{key}", []match{
			{"preserve-aabc", "", true},
			{"preserve-1bc", "", true},
			{"other-abc", "", false},
		}},
		{"two patterns reading one service as one project", "legion-{key}-session-preserve legion-{key}-session-preserve", []match{
			{"legion-acme-session-preserve", "ACME", true},
		}},
		{"a pattern opening with a hyphen", "-{key}", []match{
			{"-acme", "ACME", true},
			{"acme", "", false},
		}},
	} {
		e := validEnv()
		e["BROKER_SESSION_PRESERVE_SERVICES"] = c.setting
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("%s: Load(%q): %v", c.name, c.setting, err)
		}
		for _, row := range c.rows {
			if project, matched := cfg.SessionPreserveServices.Match(row.service); project != row.project || matched != row.matched {
				t.Errorf("%s: Match(%s) = %q, %t; want %q, %t", c.name, row.service, project, matched, row.project, row.matched)
			}
		}
	}

	tooLong := strings.Repeat("a", 55) + "{key}"
	for _, row := range []struct{ setting, pattern string }{
		{"legion-session-preserve", "legion-session-preserve"},
		{"legion-{key}-session-preserve legion-{key}-{key}", "legion-{key}-{key}"},
		{"Legion-{key}-session-preserve", "Legion-{key}-session-preserve"},
		{"legion_{key}_session_preserve", "legion_{key}_session_preserve"},
		{"legion.{key}", "legion.{key}"},
		{"legion-{KEY}", "legion-{KEY}"},
		{tooLong, tooLong},
	} {
		e := validEnv()
		e["BROKER_SESSION_PRESERVE_SERVICES"] = row.setting
		cfg, err := Load(env(e))
		if err == nil {
			t.Errorf("BROKER_SESSION_PRESERVE_SERVICES = %q loaded %+v, want a refusal", row.setting, cfg.SessionPreserveServices)
			continue
		}
		for _, want := range []string{"BROKER_SESSION_PRESERVE_SERVICES", strconv.Quote(row.pattern)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("BROKER_SESSION_PRESERVE_SERVICES = %q refused %q, which does not name %s", row.setting, err, want)
			}
		}
	}
}
