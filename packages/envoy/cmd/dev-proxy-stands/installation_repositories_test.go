package main

import (
	"reflect"
	"strings"
	"testing"
)

// TestTheInstallationRepositoriesFlagReadsEachOwnersRepositories: --installation-repositories
// takes <owner>=<repo>,... and gives the GitHub stand the repositories that owner's installation
// reaches. The conversion's gate samples them for every account a converted profile names, and
// reports an account with none as a population it could not read, which stops a broker the local
// stack starts; so what this flag carries decides whether the stack comes up at all.
//
// A repository is named without its owner, because the stand composes the full name from the two
// (proxyrulestest's github.go). A name that carries one would be listed as owner/owner/repo and
// read back as a repository outside the installation, which is the fault this refusal prevents.
func TestTheInstallationRepositoriesFlagReadsEachOwnersRepositories(t *testing.T) {
	t.Parallel()
	held := map[string][]string{}
	flag := installationRepositoryFlags{held: held}
	if err := flag.Set("acme-org=proofs,records"); err != nil {
		t.Fatalf("Set(acme-org=proofs,records) = %v; want two repositories read", err)
	}
	if err := flag.Set("ada= notes "); err != nil {
		t.Fatalf("Set(ada= notes ) = %v; want the space around a name trimmed", err)
	}
	want := map[string][]string{"acme-org": {"proofs", "records"}, "ada": {"notes"}}
	if !reflect.DeepEqual(held, want) {
		t.Fatalf("the flag read %v; want %v", held, want)
	}

	for _, row := range []struct{ value, says string }{
		{"acme-org=widgets", "twice"},
		{"beta-org", "want <owner>=<repo>"},
		{"=widgets", "want <owner>=<repo>"},
		{"beta-org=", "empty name"},
		{"beta-org=a,,b", "empty name"},
		{"beta-org=beta-org/widgets", "names an owner"},
	} {
		err := flag.Set(row.value)
		if err == nil {
			t.Fatalf("Set(%q) was taken; want a refusal saying %q", row.value, row.says)
		}
		if !strings.Contains(err.Error(), row.says) {
			t.Fatalf("Set(%q) = %v; want a refusal saying %q", row.value, err, row.says)
		}
	}
	if !reflect.DeepEqual(held, want) {
		t.Fatalf("a refused flag changed what the stand holds: %v; want %v", held, want)
	}
}
