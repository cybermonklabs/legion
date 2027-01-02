package copyrules

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

func TestAnEventNamesItsRepositoryInItsOwnBody(t *testing.T) {
	t.Parallel()
	const push, ci = "notifications.github.acme.my_lib.push.branch.main", "notifications.github.acme.my_lib.ci.check_run"
	event := func(payload string) string {
		data, err := json.Marshal(map[string]string{"payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, row := range []struct {
		name, subject, data, owner, repo string
		err                              error
	}{
		{"a name with a dot", push, event(`{"repo":"acme/my.lib"}`), "acme", "my.lib", nil},
		{"a name after a byte order mark", push, "\xef\xbb\xbf" + event(`{"repo":"acme/my.lib"}`), "acme", "my.lib", nil},
		{"another repository than the subject's", push, event(`{"repo":"other/widgets"}`), "other", "widgets", nil},
		{"no name", push, event(`{"text":"hello"}`), "", "", nil},
		{"a name without an owner", push, event(`{"repo":"/my.lib"}`), "", "", nil},
		{"a name of three parts", push, event(`{"repo":"acme/my.lib/pull"}`), "", "", nil},
		{"a payload that is no JSON", push, event("hello"), "", "", nil},
		{"a text that is no JSON", push, event(`{"repo":"acme/my.lib"}`) + "x", "", "", nil},
		{"two names", push, event(`{"repo":"acme/my.lib","Repo":"acme/other"}`), "", "", roleframe.ErrAmbiguousKey},
		{"two payloads", push, `{"payload":"{}","payload":"{}"}`, "", "", roleframe.ErrAmbiguousKey},
		{"a prototype key", push, event(`{"repo":"acme/my.lib","__proto__":{}}`), "", "", roleframe.ErrPrototypeKey},
		{"the full name of a CI event", ci, event(`{"repository":{"full_name":"acme/my.lib"}}`), "acme", "my.lib", nil},
		{"the owner and the name of a CI event", ci, event(`{"repository":{"owner":{"login":"acme"},"name":"my.lib"}}`), "acme", "my.lib", nil},
		{"the marker of a CI event's body that was left out", ci, event(`{"repository":"acme/my.lib","body_omitted":"too_large"}`), "acme", "my.lib", nil},
		{"a CI event of another repository than its subject's", ci, event(`{"repository":{"full_name":"acme/other"}}`), "", "", nil},
		{"a CI event with the field of the other events alone", ci, event(`{"repo":"acme/my.lib"}`), "", "", nil},
	} {
		owner, repo, named, err := EventRepository(row.subject, []byte(row.data))
		if owner != row.owner || repo != row.repo || named != (row.repo != "") || !errors.Is(err, row.err) || (err != nil) != (row.err != nil) {
			t.Errorf("%s: EventRepository = %q, %q, %t, %v; want %q, %q, %v", row.name, owner, repo, named, err, row.owner, row.repo, row.err)
		}
	}
}

func TestASubjectOfTheMergeStateFormNamesItsRepositoryInItsSeventhAndEighthTokens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		subject     string
		owner, name string
		ok          bool
	}{
		{"notifications.github._._.merge_state.ses_v.acme.pub.1", "acme", "pub", true},
		{"notifications.github._._.merge_state.ci.acme.widgets.7", "acme", "widgets", true},
		{"notifications.github._._.merge_state.stream.acme.widgets.7", "acme", "widgets", true},
		{"notifications.github._._.merge_state.pr.acme.widgets.7", "acme", "widgets", true},
		{"notifications.github._._.merge_state.*.acme.pub.1", "acme", "pub", true},
		{"notifications.github._._.merge_state.ses_v.acme", "", "", false},
		{"notifications.github._._.merge_state.ses_v", "", "", false},
		{"notifications.github._._.merge_state.ses_v.*.pub.1", "", "", false},
		{"notifications.github._._.merge_state.>", "", "", false},
		{"notifications.github._._.>", "", "", false},
		{"notifications.github._._.pr.1", "", "", false},
		{"notifications.github.acme.pub.pr.1", "acme", "pub", true},
		{"notifications.github.acme._.push.branch.main", "acme", "_", true},
	} {
		owner, name, ok := GithubSubjectRepository(tc.subject)
		if owner != tc.owner || name != tc.name || ok != tc.ok {
			t.Errorf("GithubSubjectRepository(%q) = %q, %q, %t, want %q, %q, %t", tc.subject, owner, name, ok, tc.owner, tc.name, tc.ok)
		}
	}
}
