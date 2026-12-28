package policy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// scopeAndAllow is a profile's GitHub scope and allow as a person writes them; an empty allow is one
// left out.
type scopeAndAllow struct{ github, allow string }

// inProfilesFile is the scope and the allow the profiles file serves an entry of them with, encoded as
// the conversion encodes them.
func (s scopeAndAllow) inProfilesFile(t *testing.T) (scopeAndAllow, error) {
	t.Helper()
	entry := `{"name":"WIDGETS_READ","source":"WIDGETS_APP","proxy":"github","github":` + s.github
	if s.allow != "" {
		entry += `,"allow":` + s.allow
	}
	profiles, err := policy.ParseProfiles([]byte(policytest.KindsFile(entry + "}")))
	if err != nil {
		return scopeAndAllow{}, err
	}
	served := profiles.Lookup("WIDGETS_READ")
	github, err := json.Marshal(served.GitHub)
	if err != nil {
		t.Fatal(err)
	}
	allow, err := json.Marshal(served.Allow)
	if err != nil {
		t.Fatal(err)
	}
	return scopeAndAllow{string(github), string(allow)}, nil
}

// inRow is the scope and the allow of a profile row written with them.
func (s scopeAndAllow) inRow() (scopeAndAllow, error) {
	row, err := policy.CanonicalProfileRow(policyrev.ProfileRow{
		Name: "WIDGETS_READ", Credential: "WIDGETS_APP", ProxyKind: "github", GitHub: json.RawMessage(s.github), Allow: json.RawMessage(s.allow),
	})
	return scopeAndAllow{string(row.GitHub), string(row.Allow)}, err
}

// TestARowMeansWhatItsProfilesFileEntryMeans: a scope and an allow written in a profile row come out
// as the profiles file serves the same text. The profiles file is the other side of each comparison,
// and not a copy of what it accepts.
func TestARowMeansWhatItsProfilesFileEntryMeans(t *testing.T) {
	t.Parallel()
	const scope = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"},"value":"installations"}`
	const allow = `[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]`
	for _, row := range []struct {
		name          string
		written, want scopeAndAllow
	}{
		{"written in full", scopeAndAllow{scope, allow}, scopeAndAllow{scope, allow}},
		{"the value left out", scopeAndAllow{strings.Replace(scope, `,"value":"installations"`, "", 1), allow}, scopeAndAllow{scope, allow}},
		{"logins in another case", scopeAndAllow{strings.ReplaceAll(strings.Replace(scope, `"acme/widgets"`, `"ACME/widgets","acme/widgets"`, 1), `["acme"]`, `["Acme"]`), allow}, scopeAndAllow{scope, allow}},
		{"no allow", scopeAndAllow{scope, ""}, scopeAndAllow{scope, "null"}},
		{"a null allow", scopeAndAllow{scope, "null"}, scopeAndAllow{scope, "null"}},
		{"an allow of nothing", scopeAndAllow{scope, "[]"}, scopeAndAllow{scope, "[]"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			filed, err := row.written.inProfilesFile(t)
			if err != nil {
				t.Fatalf("the profiles file refuses the entry: %v", err)
			}
			written, err := row.written.inRow()
			if err != nil {
				t.Fatalf("the row is refused: %v", err)
			}
			if written != filed || written != row.want {
				t.Errorf("the row holds %+v and the profiles file serves %+v; want both %+v", written, filed, row.want)
			}
		})
	}
}

// TestARowRefusesTheNamesItsProfilesFileRefuses: a name the profiles file does not know is refused in
// a row too, each naming it by its path, at any depth. A row that read past one would hold a wider
// profile than its author wrote.
func TestARowRefusesTheNamesItsProfilesFileRefuses(t *testing.T) {
	t.Parallel()
	const scope = `{"accounts":["acme"],"permissions":{"metadata":"read"}}`
	for _, row := range []struct {
		name, path string
		written    scopeAndAllow
	}{
		{"repository", "github", scopeAndAllow{`{"accounts":["acme"],"repository":["acme/widgets"],"permissions":{"metadata":"read"}}`, ""}},
		{"permission", "github", scopeAndAllow{`{"accounts":["acme"],"permission":{"metadata":"read"}}`, ""}},
		{"path_prefix", "allow.0", scopeAndAllow{scope, `[{"method":"GET","path_prefix":"/repos/acme/widgets"}]`}},
		{"hosts", "allow.1", scopeAndAllow{scope, `[{"method":"GET","pathPrefix":"/"},{"method":"POST","pathPrefix":"/","hosts":"api.github.com"}]`}},
	} {
		t.Run(row.path+"."+row.name, func(t *testing.T) {
			if _, err := row.written.inProfilesFile(t); err == nil || !strings.Contains(err.Error(), `unknown field "`+row.name+`" in profiles.0.`+row.path) {
				t.Errorf("the profiles file answers %v; want it to refuse %s in %s", err, row.name, row.path)
			}
			if _, err := row.written.inRow(); err == nil || !strings.Contains(err.Error(), `unknown field "`+row.name+`" in `+row.path) {
				t.Errorf("the row answers %v; want it to refuse %s in %s", err, row.name, row.path)
			}
		})
	}
}

// TestARowRefusesSpellingsItsProfilesFileTakes: a name in another case, and one written twice, is
// refused in a row with its path. The profiles file takes each as it always has and serves the limit
// it names, which is the other half of each row here: the row's rule is its own, and leaves the file's
// alone.
func TestARowRefusesSpellingsItsProfilesFileTakes(t *testing.T) {
	t.Parallel()
	const scope = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"},"value":"installations"}`
	const allow = `[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]`
	exact := scopeAndAllow{scope, allow}
	for _, row := range []struct {
		right, wrong, refusal string
	}{
		{`"repositories"`, `"Repositories"`, `unknown field "Repositories" in github`},
		{`"pathPrefix"`, `"pathprefix"`, `unknown field "pathprefix" in allow.0`},
		{`"repositories"`, `"repositories":["acme/gadgets"],"repositories"`, `field "repositories" is written twice in github`},
		{`"metadata"`, `"metadata":"write","metadata"`, `field "metadata" is written twice in github.permissions`},
		{`"pathPrefix"`, `"pathPrefix":"/","pathPrefix"`, `field "pathPrefix" is written twice in allow.0`},
		{`"accounts"`, `"Accounts":["other"],"accounts"`, `unknown field "Accounts" in github`},
	} {
		t.Run(row.refusal, func(t *testing.T) {
			written := scopeAndAllow{strings.Replace(scope, row.right, row.wrong, 1), strings.Replace(allow, row.right, row.wrong, 1)}
			if written == exact {
				t.Fatalf("neither the scope nor the allow holds %s", row.right)
			}
			if served, err := written.inProfilesFile(t); err != nil || served != exact {
				t.Errorf("the profiles file serves %+v, %v; want %+v, as every release reads it", served, err, exact)
			}
			if _, err := written.inRow(); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the row answers %v; want a refusal saying %s", err, row.refusal)
			}
		})
	}
}
