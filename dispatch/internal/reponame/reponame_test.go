package reponame

import (
	"errors"
	"strings"
	"testing"
)

func TestSplitGitHubRepoBoundsTheNameAsTheGitHubPathCarriesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		full string
		ok   bool
	}{
		{full: "acme/widgets", ok: true},
		{full: "Acme/Widgets.git", ok: true},
		{full: "acme/" + strings.Repeat("a", 100), ok: true},
		{full: "acme/" + strings.Repeat("a", 101)},
		{full: "acme/" + strings.Repeat("a", 96) + ".git", ok: true},
		{full: "acme/" + strings.Repeat("a", 97) + ".git"},
		{full: "acme/" + strings.Repeat("a", 100) + ".git"},
		{full: "acme/x.git.git", ok: true},
		{full: "acme/.git"},
		{full: "acme/...git"},
		{full: "acme/..git"},
		{full: "acme/.."},
		{full: "acme/."},
		{full: "acme/"},
		{full: "acme"},
		{full: "-acme/widgets"},
	} {
		owner, name, err := SplitGitHubRepo(row.full)
		switch {
		case row.ok && (err != nil || owner+"/"+name != row.full):
			t.Errorf("SplitGitHubRepo(%q) = %q, %q, %v; want its halves as written", row.full, owner, name, err)
		case !row.ok && (!errors.Is(err, ErrNotGitHubRepo) || !strings.Contains(err.Error(), `"`+row.full+`"`)):
			t.Errorf("SplitGitHubRepo(%q) = %q, %q, %v; want ErrNotGitHubRepo naming it", row.full, owner, name, err)
		}
	}
}

func TestPathReadsARepositoryWithASpaceAroundItAndRefusesEveryOtherPathAsItCame(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ owner, repo, want string }{
		{owner: "acme", repo: "widgets", want: "acme/widgets"},
		{owner: "Acme", repo: "Widgets.git", want: "acme/widgets"},
		{owner: "acme", repo: "widgets ", want: "acme/widgets"},
		{owner: " acme", repo: "widgets", want: "acme/widgets"},
		{owner: "acme ", repo: "widgets"},
		{owner: "acme", repo: " widgets"},
		{owner: "acme", repo: ".git"},
		{owner: "", repo: "widgets"},
	} {
		owner, name, err := Path(row.owner, row.repo)
		if row.want == "" {
			want := `the path must name a repository "owner/name" (got "` + row.owner + "/" + row.repo + `")`
			if err == nil || err.Error() != want {
				t.Errorf("Path(%q, %q) = %q, %q, %v; want the error %s", row.owner, row.repo, owner, name, err, want)
			}
			continue
		}
		if err != nil || owner+"/"+name != row.want {
			t.Errorf("Path(%q, %q) = %q, %q, %v; want %s", row.owner, row.repo, owner, name, err, row.want)
		}
	}
}

func TestKeyReadsARepositoryWithASpaceAroundItAndRefusesEveryOtherValueAsItCame(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ raw, want string }{
		{raw: "acme/widgets", want: "acme/widgets"},
		{raw: "Acme/Widgets.git", want: "acme/widgets"},
		{raw: " acme/widgets\n", want: "acme/widgets"},
		{raw: "acme /widgets"},
		{raw: "acme/widgets/extra"},
		{raw: "/widgets"},
		{raw: "acme"},
		{raw: ""},
	} {
		owner, name, err := Key(row.raw)
		if row.want == "" {
			want := `repo must name a repository "owner/name" (got "` + row.raw + `")`
			if err == nil || err.Error() != want {
				t.Errorf("Key(%q) = %q, %q, %v; want the error %s", row.raw, owner, name, err, want)
			}
			continue
		}
		if err != nil || owner+"/"+name != row.want {
			t.Errorf("Key(%q) = %q, %q, %v; want %s", row.raw, owner, name, err, row.want)
		}
	}
}
