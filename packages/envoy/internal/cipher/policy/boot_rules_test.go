package policy

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// TestTheBootReadsTheKindsTheSetServes: the kinds a broker starts its proxy on are the ones the set
// it then loads holds for the same file and rows, whatever the file still says of a moved profile. A
// deployment with no rows starts on the file's rules unchanged.
func TestTheBootReadsTheKindsTheSetServes(t *testing.T) {
	t.Parallel()
	row := rulesRow(t)
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: rulesApp}}, Profiles: []policyrev.ProfileRow{row}}
	narrow := `{"hosts": ["` + rulesHost + `"], "headers": ["Authorization"], "allow": [{"method": "GET", "pathPrefix": "` + rulesRead + `"}]}`
	wide := `{"hosts": ["` + rulesHost + `", "` + rulesGit + `"], "headers": ["Authorization"]}`
	for name, entry := range map[string]string{
		"the entry is still in the file":                        narrow,
		"the entry is still in the file and wider than the row": wide,
		"the entry is gone from the file":                       "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := rulesFile(t, entry)
			if rules, stored := file.RulesWith(policyrev.Rows{}); !reflect.DeepEqual(rules, file.FileRules()) || len(stored) != 0 {
				t.Errorf("with no rows the proxy starts on %+v for the stored profiles %v; want the file's own rules and no profile", rules, stored)
			}
			rules, stored := file.RulesWith(rows)
			served := rowRules(file, rulesServed(t), map[string]policyrev.ProfileRow{rulesMoved: row}, []proxyrules.Kind{rulesRowKind(t)})
			if !reflect.DeepEqual(rules.Kinds, served.Kinds) {
				t.Errorf("the proxy starts on the kinds %+v; the set it loads holds %+v", rules.Kinds, served.Kinds)
			}
			if !slices.Equal(stored, []string{rulesMoved}) || len(kindsNamed(rules, rulesRowKind(t).Name)) != 1 {
				t.Errorf("the proxy starts for the stored profiles %v on the kinds %+v; want %s behind its row's own kind", stored, rules.Kinds, rulesMoved)
			}
		})
	}
}

// TestARowNobodyCanReadAddsNoHostAtBoot: a row that is served to nobody for what it holds gives the
// proxy no kind, and its entry in the file gives none in its place. The kinds of the profiles that
// did not move are there each time, so a build that answered no kind at all fails too.
func TestARowNobodyCanReadAddsNoHostAtBoot(t *testing.T) {
	t.Parallel()
	held := []policyrev.CredentialRow{{Name: rulesApp}}
	for _, c := range []struct {
		name        string
		credentials []policyrev.CredentialRow
		damage      func(*policyrev.ProfileRow)
	}{
		{"its kind is gone", held, func(row *policyrev.ProfileRow) { row.PrivateKind = nil }},
		{"its kind is not whole", held, func(row *policyrev.ProfileRow) {
			row.PrivateKind = json.RawMessage(`{"name": "` + row.ProxyKind + `", "hosts": ["` + rulesHost + `"]}`)
		}},
		{"its GitHub scope is not one", held, func(row *policyrev.ProfileRow) { row.GitHub = json.RawMessage(`{"repository": ["acme/widgets"]}`) }},
		{"no row holds its credential", nil, func(*policyrev.ProfileRow) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			row := rulesRow(t)
			c.damage(&row)
			file := rulesFile(t, `{"hosts": ["`+rulesHost+`", "`+rulesGit+`"], "headers": ["Authorization"]}`)
			rules, stored := file.RulesWith(policyrev.Rows{Credentials: c.credentials, Profiles: []policyrev.ProfileRow{row}})
			if len(stored) != 0 || len(kindsNamed(rules, rulesRowKind(t).Name)) != 0 {
				t.Errorf("the proxy starts for the stored profiles %v on the kinds %+v; want nothing of %s", stored, rules.Kinds, rulesMoved)
			}
			if len(kindsNamed(rules, policyrev.PrivateKindName(rulesStays))) != 1 {
				t.Errorf("the proxy starts on the kinds %+v; want the kind of %s, which did not move", rules.Kinds, rulesStays)
			}
		})
	}
}
