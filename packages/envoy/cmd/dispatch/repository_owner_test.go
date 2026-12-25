package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheRepositoryCheckFailsOnAnUnmappedRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email) values ('owner@example.com');
		insert into projects (key, name, default_assignee) values
			('OWN', 'Own', 'owner@example.com'), ('OTHER', 'Other', 'owner@example.com');
		insert into issues (key, project_key, number, title, repo, created_by)
		values ('OWN-1', 'OWN', 1, 'Unmapped repository', 'acme/unmapped', '{"kind":"user","id":"owner@example.com"}');
	`); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), append([]string{"repository-owner"}, args...), env, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	if code, output := run("--check", "OWN"); code != 1 || !strings.Contains(output, "acme/unmapped") || !strings.Contains(output, "unowned") {
		t.Fatalf("unmapped repository: exit %d output %s", code, output)
	}
	if code, output := run("Acme/Unmapped", "OWN"); code != 0 {
		t.Fatalf("map repository: exit %d output %s", code, output)
	}
	if code, output := run("--check", "OWN"); code != 0 || !strings.Contains(output, "acme/unmapped") || !strings.Contains(output, "OWN") {
		t.Fatalf("mapped repository: exit %d output %s", code, output)
	}
	for _, visibility := range []string{"public", "private"} {
		if code, output := run("acme/unmapped", "OTHER"); code != 0 {
			t.Fatalf("give the repository to another project: exit %d output %s", code, output)
		}
		if visibility == "private" {
			if err := database.PrepareRepositoryPrivacy(t.Context(), "OTHER"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'OTHER'`, visibility); err != nil {
			t.Fatal(err)
		}
		if code, output := run("--check", "OWN"); code != 1 || !strings.Contains(output, "acme/unmapped") || !strings.Contains(output, "OTHER") {
			t.Fatalf("a %s project owns the repository OWN works in: exit %d output %s", visibility, code, output)
		}
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'OTHER'`); err != nil {
			t.Fatal(err)
		}
	}
	if code, output := run("acme/unmapped", "OWN"); code != 0 {
		t.Fatalf("return the repository to OWN: exit %d output %s", code, output)
	}
	if code, output := run("--check", "MISSING"); code != 2 {
		t.Fatalf("missing project: exit %d output %s", code, output)
	}
	if code, output := run("not-a-repository", "OWN"); code != 2 {
		t.Fatalf("invalid repository: exit %d output %s", code, output)
	}
	if code, output := run("acme/unmapped", "--clear"); code != 0 {
		t.Fatalf("clear repository: exit %d output %s", code, output)
	}
}
