package main

import (
	"strings"
	"testing"
)

// Key-value, shaped like the pinned role claim key (contracts.RoleClaimKey,
// contracts/subject_project.go:382, through ClaimProject at :389 and RoleClaimOf at :413): the key
// is the bare role when the claim's project is the role's own project, and project.role only for
// a project the claim asks for. A project that ClaimProject takes from RoleProject(role) is the
// role's own project, so for it RoleClaimKey always returns the bare role. The role claim writes
// have no key _.*, which no claim has: an unscoped role's own project is _ and its key is the bare
// role.
func TestNATSFaultKeyValueKeyBuilderBranchOnSameCall(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

const NoProject = "_"

var projectKey = regexp.MustCompile("^[A-Z][A-Z0-9]*$")

func projectOfToken(token string) string {
	if projectKey.MatchString(token) {
		return token
	}
	return NoProject
}

func RoleProject(role string) string {
	rest, found := strings.CutPrefix(role, "legion-")
	if !found {
		return NoProject
	}
	token, after, found := strings.Cut(rest, "-")
	if !found || after == "" {
		return NoProject
	}
	return projectOfToken(strings.ToUpper(token))
}

func RoleClaimKey(project, role string) string {
	if project == RoleProject(role) {
		return role
	}
	return project + "." + role
}

func ClaimProject(role, requested string) (string, error) {
	own := RoleProject(role)
	if requested == "" {
		return own, nil
	}
	if own != NoProject {
		if requested != own {
			return "", fmt.Errorf("role %s works for project %s, not %s", role, own, requested)
		}
		return own, nil
	}
	if !projectKey.MatchString(requested) && requested != NoProject {
		return "", fmt.Errorf("project %s is no project key", requested)
	}
	return requested, nil
}

func claimKey(role, requested string) (string, error) {
	project, err := ClaimProject(role, requested)
	if err != nil {
		return "", err
	}
	return RoleClaimKey(project, role), nil
}

func Claim(ctx context.Context, js jetstream.JetStream, role, requested string) error {
	kv, err := js.KeyValue(ctx, "fixture_roles")
	if err != nil {
		return err
	}
	key, err := claimKey(role, requested)
	if err != nil {
		return err
	}
	_, err = kv.Update(ctx, key, nil, 0)
	return err
}
`)
	vias := natsResourceVias(t, w.nats(), "kv.Update(ctx, key, nil, 0)")
	for _, v := range vias {
		if strings.HasPrefix(v.Name, "_.") {
			t.Errorf("the claim key %s puts the no-project token before the role, which RoleClaimKey never does: %+v", v.Name, vias)
		}
		if strings.Contains(v.Open, "_.{role}") {
			t.Errorf("the claim key should not keep the alternative _.{role}, which RoleClaimKey never returns: %+v", v)
		}
	}
	shaped := false
	for _, v := range vias {
		shaped = shaped || strings.Contains(v.Open, "one of 2 values on separate paths: {role} | {requested}.{role};")
	}
	if !shaped {
		t.Errorf("the claim key should be the role or requested.role and nothing else: %+v", vias)
	}
}
