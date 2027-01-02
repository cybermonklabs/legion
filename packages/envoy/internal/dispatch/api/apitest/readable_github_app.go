//go:build testhooks

package apitest

func ReadableGitHubApp(repos ...string) *FakeGitHubApp {
	fake := &FakeGitHubApp{Installations: map[string]string{}, Repos: map[string]*FakeArchitectureRepo{}}
	for _, repo := range repos {
		fake.Installations[repo] = "read"
		fake.Repos[repo] = &FakeArchitectureRepo{Commit: ShaOne}
	}
	return fake
}
