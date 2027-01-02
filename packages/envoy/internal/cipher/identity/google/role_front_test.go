package google_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/rolefront"
)

const roleGroupForm = "access-broker-{role}@example.com"

func machineRoles(t *testing.T, account string, roles ...string) context.Context {
	t.Helper()
	front, err := rolefront.Enforce(roleGroupForm, "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	h := http.Header{rolefront.SubjectPrincipalHeader: {account}}
	if roles != nil {
		groups := make([]string, 0, len(roles))
		for _, role := range roles {
			groups = append(groups, strings.ReplaceAll(roleGroupForm, "{role}", role))
		}
		h.Set(rolefront.SubjectRolesHeader, strings.Join(groups, ","))
	}
	return identity.WithFrontRoles(context.Background(), identity.ReadFrontRoles(front, h, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader))
}

func machineUnder(p *google.Provider, ctx context.Context, token map[string]any, session string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{TokenType: google.SubjectTokenType, Subject: token, Session: session, Context: ctx})
}

func TestUnderAnEnforcingFrontAMachineIsHeldToItsServiceRole(t *testing.T) {
	t.Parallel()
	p, err := google.New(google.Config{Machines: machines, SignInDomain: signInDomain, RolesDecide: true})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	pool := googleToken(poolAccount, true, "", "")
	if got, err := machineUnder(p, machineRoles(t, poolAccount, "service-"+poolService), pool, "example-pool-1"); err != nil || got.Fleet != poolService || got.Service != poolService {
		t.Fatalf("a machine in its entry's service's group = %+v, %v; want its service's token", got, err)
	}
	for _, c := range []struct {
		name  string
		ctx   context.Context
		token map[string]any
		want  []error
	}{
		{name: "a request with no reading of the headers", ctx: context.Background(), token: pool, want: []error{identity.ErrRoleRefused, identity.ErrNoFrontReading}},
		{name: "no roles header", ctx: machineRoles(t, poolAccount), token: pool, want: []error{identity.ErrRoleRefused, rolefront.ErrMissing}},
		{name: "another service's group", ctx: machineRoles(t, poolAccount, "service-"+pinnedService), token: pool, want: []error{identity.ErrRoleRefused}},
		{name: "no service's group", ctx: machineRoles(t, poolAccount, "read-only"), token: pool, want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
		{name: "an entry that gives a person", ctx: machineRoles(t, pinnedAccount, "service-"+pinnedService), token: googleToken(pinnedAccount, true, cloudProject, instanceName), want: []error{identity.ErrRoleRefused}},
		{name: "an account no entry lists, whatever its roles", ctx: machineRoles(t, strangerAccount, "service-"+poolService), token: googleToken(strangerAccount, true, "", ""), want: []error{exchange.ErrNoEntry}},
	} {
		got, err := machineUnder(p, c.ctx, c.token, "example-pool-1")
		for _, want := range c.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: Decide = %+v, %v; want it to be %v", c.name, got, err, want)
			}
		}
	}
}

func TestWithTheRoleFrontOffAMachineReadsNoRole(t *testing.T) {
	t.Parallel()
	p := listed(t)
	got, err := machineUnder(p, machineRoles(t, poolAccount, "service-"+pinnedService), googleToken(poolAccount, true, "", ""), "example-pool-1")
	if err != nil || got.Fleet != poolService {
		t.Fatalf("a machine whose context names another service's role, with the front off = %+v, %v; want its entry's service", got, err)
	}
}

func TestAVMFamilyTheFrontLeavesOutKeepsItsList(t *testing.T) {
	t.Parallel()
	front, err := rolefront.Enforce(roleGroupForm, "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	for _, c := range []struct {
		name     string
		families []identity.RoleFamily
		decides  bool
	}{
		{name: "every family", decides: true},
		{name: "the vm family alone", families: []identity.RoleFamily{identity.RoleVMs}, decides: true},
		{name: "every family but vm", families: []identity.RoleFamily{identity.RolePowers, identity.RoleRegistrars, identity.RoleServices, identity.RoleExchange}},
	} {
		config := google.Config{Machines: machines, SignInDomain: signInDomain}.WithShared(identity.Shared{RoleFront: identity.NewRoleFront(front, c.families...)}).(google.Config)
		p, err := google.New(config)
		if err != nil {
			t.Fatalf("google.New: %v", err)
		}
		got, err := machineUnder(p, context.Background(), googleToken(poolAccount, true, "", ""), "example-pool-1")
		if c.decides && !errors.Is(err, identity.ErrNoFrontReading) {
			t.Errorf("%s: a machine trade with no reading = %+v, %v; want %v", c.name, got, err, identity.ErrNoFrontReading)
		}
		if !c.decides && (err != nil || got.Fleet != poolService) {
			t.Errorf("%s: a machine trade with no reading = %+v, %v; want its entry's service: BROKER_VM_SERVICES decides", c.name, got, err)
		}
		workload := "wp-example-pool@example-project.iam.gserviceaccount.com"
		if _, err := machineUnder(p, context.Background(), googleToken(workload, true, "", ""), "example-pool-1"); !errors.Is(err, identity.ErrWorkloadPrincipal) {
			t.Errorf("%s: a workload principal's machine token = %v, want %v whatever the families", c.name, err, identity.ErrWorkloadPrincipal)
		}
	}
}
