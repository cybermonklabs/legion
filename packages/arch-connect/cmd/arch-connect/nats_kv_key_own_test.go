package main

import (
	"strings"
	"testing"
)

// Key-value, shaped like the pinned contracts.RoleClaimOf (contracts/subject_project.go:413): on
// the error path it keys the claim with RoleClaimKey(own, name) where own := RoleProject(name), a
// direct call that the test project == RoleProject(role) compares with itself, so that key is the
// bare role; and ClaimProject returns the requested project only past if requested == "", so
// requested.role never starts with the dot of an empty project. The role claim writes
// (store/role_claim.go:149 and 12 more rows) have none of the keys _.*, {ToUpper}.{role}, _.{role}
// and .{role}, which no claim has.
func TestNATSFaultKeyValueKeyBuilderOwnProjectCall(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"errors"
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
			return "", errors.New("the role works for another project")
		}
		return own, nil
	}
	if !projectKey.MatchString(requested) && requested != NoProject {
		return "", errors.New("no project key")
	}
	return requested, nil
}

func CanonicalRole(role string) (string, string, bool) {
	if project, name, found := strings.Cut(role, "/"); found {
		return project, name, false
	}
	return "", role, true
}

type RoleClaimName struct {
	Project string
	Role    string
	Key     string
}

func RoleClaimOf(role string) (RoleClaimName, error) {
	requested, name, legacy := CanonicalRole(role)
	if legacy {
		requested = ""
	}
	project, err := ClaimProject(name, requested)
	if err != nil {
		own := RoleProject(name)
		return RoleClaimName{Project: own, Role: name, Key: RoleClaimKey(own, name)}, err
	}
	return RoleClaimName{Project: project, Role: name, Key: RoleClaimKey(project, name)}, nil
}

func Claim(ctx context.Context, js jetstream.JetStream, role string) error {
	kv, err := js.KeyValue(ctx, "fixture_roles")
	if err != nil {
		return err
	}
	claim, _ := RoleClaimOf(role)
	_, err = kv.Update(ctx, claim.Key, nil, 0)
	return err
}
`)
	vias := natsResourceVias(t, w.nats(), "kv.Update(ctx, claim.Key, nil, 0)")
	listed := false
	for _, v := range vias {
		t.Logf("via %s %q open=%q", v.Store, v.Name, v.Open)
		if strings.HasPrefix(v.Name, "_.") || strings.HasPrefix(v.Name, ".") {
			t.Errorf("the claim key %s is no key RoleClaimOf gives: %+v", v.Name, v)
		}
		_, list, found := strings.Cut(v.Open, "values on separate paths: ")
		if !found {
			continue
		}
		listed = true
		list, _, _ = strings.Cut(list, ";")
		for _, alt := range strings.Split(list, " | ") {
			if strings.HasPrefix(alt, "_.") || strings.HasPrefix(alt, ".") || strings.Contains(alt, "ToUpper") {
				t.Errorf("the claim key keeps the alternative %s, which RoleClaimOf never gives (the role's own project keys the bare role; requested is not empty there): %s", alt, list)
			}
		}
	}
	if !listed {
		t.Errorf("the claim key should be the role or requested.role: %+v", vias)
	}
}
