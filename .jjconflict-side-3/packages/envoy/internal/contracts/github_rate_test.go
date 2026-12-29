package contracts

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

func TestTheGithubRateSubjectsOfEachScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ kind, id, account, want string }{
		{GithubRateScopeInstallation, "171974194", "octo-org", "notifications.envoy.github_rate.octo-org._"},
		{GithubRateScopeApp, "5341305", "", "notifications.envoy.github_rate._app.5341305"},
		{GithubRateScopeNone, "dispatch", "", "notifications.envoy.github_rate._none.dispatch"},
		{GithubRateScopeInstallation, "7", "a.b", "notifications.envoy.github_rate.a_b._"},
	} {
		got := GithubRateSubject(row.kind, row.id, row.account)
		if got != row.want {
			t.Errorf("GithubRateSubject(%q, %q, %q) = %q, want %q", row.kind, row.id, row.account, got, row.want)
		}
		if !server.SubjectMatchesFilter(got, GithubRateTopicPrefix+"*.*") {
			t.Errorf("%s is not two tokens under %s", got, GithubRateTopicPrefix)
		}
		for _, lane := range []string{GithubTopicPrefix + ">", "notifications.dispatch.>"} {
			if server.SubjectMatchesFilter(got, lane) {
				t.Errorf("%s falls under %s", got, lane)
			}
		}
	}
}

func TestTheGithubRateLaneIsCoveredByAFilterThatTakesAllOfIt(t *testing.T) {
	t.Parallel()
	lane := GithubRateTopicPrefix + ">"
	for filter, want := range map[string]bool{
		"notifications.envoy.github_rate.>": true, "notifications.envoy.>": true, "notifications.>": true, ">": true,
		"notifications.*.github_rate.>": true, "notifications.envoy.github_rate.*.*": false, "notifications.envoy.github_rate._app.>": false,
		"notifications.envoy.kept.>": false, "notifications.ci.>": false, "notifications.envoy": false,
	} {
		if got := FilterCovers(filter, lane); got != want {
			t.Errorf("FilterCovers(%q, %q) = %t, want %t", filter, lane, got, want)
		}
	}
	if !ReadsGithubRateLane("", []string{"notifications.dispatch.>", lane}) || !ReadsGithubRateLane("notifications.>", nil) {
		t.Error("a consumer with a covering filter does not read the lane")
	}
	if ReadsGithubRateLane("", []string{"notifications.dispatch.>", "notifications.github.>"}) || ReadsGithubRateLane("", nil) {
		t.Error("a consumer with no covering filter reads the lane")
	}
}

func TestEachGithubRateEnvelopeValidates(t *testing.T) {
	t.Parallel()
	for _, program := range []string{"dispatch", "legion-daemon"} {
		for _, scope := range []struct{ kind, id, account string }{
			{GithubRateScopeInstallation, "171974194", "octo-org"},
			{GithubRateScopeApp, "5341305", ""},
			{GithubRateScopeNone, program, ""},
		} {
			id := "github-rate." + program + ".d.p/1.1." + scope.kind + "." + scope.id + ".1"
			envelope := GithubRateEnvelope(program, id, GithubRateSubject(scope.kind, scope.id, scope.account),
				GithubRateSummary(program, scope.kind, scope.id, 1, 0, 0), []byte(`{}`))
			if err := envelope.Validate(); err != nil {
				t.Errorf("%s %s envelope: %v", program, scope.kind, err)
			}
			if envelope.Source != program || envelope.DedupeKey != id || envelope.SourceEventID != id {
				t.Errorf("%s %s envelope: source %q, dedupe_key %q, source_event_id %q", program, scope.kind, envelope.Source, envelope.DedupeKey, envelope.SourceEventID)
			}
		}
	}
}
