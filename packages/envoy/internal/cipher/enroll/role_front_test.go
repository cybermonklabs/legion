package enroll

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	rolesGroupForm      = "access-broker-{role}@example.com"
	otherWorkerAccount  = "system:serviceaccount:legion:legion-other-worker"
	unmappedPodAccount  = "system:serviceaccount:legion:legion-unmapped"
	workerPodPrincipal  = "wp-legion-worker@example-project.iam.gserviceaccount.com"
	noFrontReading      = "<no reading>"
	missingRolesHeader  = "<missing>"
	repeatedRolesHeader = "<repeated>"
)

func frontContext(t *testing.T, roles ...string) context.Context {
	t.Helper()
	if len(roles) == 1 && roles[0] == noFrontReading {
		return context.Background()
	}
	front, err := rolefront.Enforce(rolesGroupForm, "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	groups := make([]string, 0, len(roles))
	for _, role := range roles {
		groups = append(groups, strings.ReplaceAll(rolesGroupForm, "{role}", role))
	}
	h := http.Header{rolefront.SubjectPrincipalHeader: {workerPodPrincipal}}
	switch {
	case len(roles) == 1 && roles[0] == missingRolesHeader:
	case len(roles) == 1 && roles[0] == repeatedRolesHeader:
		h.Add(rolefront.SubjectRolesHeader, strings.ReplaceAll(rolesGroupForm, "{role}", "exchange-acme"))
		h.Add(rolefront.SubjectRolesHeader, strings.ReplaceAll(rolesGroupForm, "{role}", "exchange-acme"))
	default:
		h.Set(rolefront.SubjectRolesHeader, strings.Join(groups, ","))
	}
	return identity.WithFrontRoles(context.Background(), identity.ReadFrontRoles(front, h, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader))
}

func newRolesEnrollRig(t *testing.T) (podRig, *projectaccesstest.Server) {
	t.Helper()
	r := newPodRig(t)
	pods, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{
		{Account: workerPodAccount, Project: "ACME", Person: adaPerson},
		{Account: otherWorkerAccount, Project: "OTHER", Person: adaPerson},
	}})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	r.svc.Subjects, r.svc.Policy = registry, registry.Policy()
	r.svc.ServicesByAccount = map[string]string{workerPodAccount: podLoginService, otherWorkerAccount: podLoginService, unmappedPodAccount: podLoginService}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"ACME":  {Visibility: "private", Owner: adaPerson},
		"OTHER": {Visibility: "private", Owner: gracePerson},
	}, nil)
	r.svc.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	r.svc.ServiceFromRoles, r.svc.ExchangeFromRoles = true, true
	return r, dispatch
}

func (r podRig) enrollUnder(t *testing.T, ctx context.Context, cred Credential, account string) error {
	t.Helper()
	_, err := r.svc.Create(ctx, cred, r.podEnrollment(t, cred, account, "pod-uid-"+uuid.NewString()))
	return err
}

func TestUnderAnEnforcingFrontAPodsEnrollmentIsHeldToItsRoles(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	for _, c := range []struct {
		name    string
		account string
		roles   []string
	}{
		{name: "the bound service and the mapped project's exchange role", account: workerPodAccount, roles: []string{"service-legion-daemon", "exchange-acme"}},
		{name: "roles beyond what the lists map", account: workerPodAccount, roles: []string{"service-legion-daemon", "exchange-acme", "jobs-other", "issue-create"}},
		{name: "a pod the exchange maps nothing for, in its service's group", account: unmappedPodAccount, roles: []string{"service-legion-daemon"}},
	} {
		if err := r.enrollUnder(t, frontContext(t, c.roles...), launcher, c.account); err != nil {
			t.Errorf("%s: Create = %v, want an enrollment", c.name, err)
		}
	}
	for _, c := range []struct {
		name    string
		account string
		roles   []string
		want    []error
	}{
		{name: "a request with no reading of the headers", account: workerPodAccount, roles: []string{noFrontReading}, want: []error{identity.ErrRoleRefused, identity.ErrNoFrontReading}},
		{name: "no roles header", account: workerPodAccount, roles: []string{missingRolesHeader}, want: []error{identity.ErrRoleRefused, rolefront.ErrMissing}},
		{name: "the roles header twice", account: workerPodAccount, roles: []string{repeatedRolesHeader}, want: []error{identity.ErrRoleRefused, rolefront.ErrRepeated}},
		{name: "another service's group", account: workerPodAccount, roles: []string{"service-other", "exchange-acme"}, want: []error{identity.ErrRoleRefused}},
		{name: "no service's group", account: workerPodAccount, roles: []string{"exchange-acme"}, want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
		{name: "two services' groups", account: workerPodAccount, roles: []string{"service-legion-daemon", "service-other", "exchange-acme"}, want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
		{name: "no role of the mapped project", account: workerPodAccount, roles: []string{"service-legion-daemon", "exchange-other"}, want: []error{identity.ErrRoleRefused}},
		{name: "a job's role of the mapped project, which acts for no person", account: workerPodAccount, roles: []string{"service-legion-daemon", "jobs-acme"}, want: []error{identity.ErrRoleRefused}},
		{name: "a mapped person who is not the project's owner", account: otherWorkerAccount, roles: []string{"service-legion-daemon", "exchange-other"}, want: []error{identity.ErrRoleRefused}},
		{name: "a pod the exchange maps nothing for, in no service's group", account: unmappedPodAccount, roles: []string{"exchange-acme"}, want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
	} {
		err := r.enrollUnder(t, frontContext(t, c.roles...), launcher, c.account)
		for _, want := range c.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: Create = %v, want it to be %v", c.name, err, want)
			}
		}
	}
}

func TestUnderAnEnforcingFrontAPodsEnrollmentWaitsForDispatchToNameTheOwner(t *testing.T) {
	t.Parallel()
	r, dispatch := newRolesEnrollRig(t)
	dispatch.SetDown(true)
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	if err := r.enrollUnder(t, frontContext(t, "service-legion-daemon", "exchange-acme"), launcher, workerPodAccount); !errors.Is(err, ErrProjectsUnchecked) {
		t.Errorf("while Dispatch cannot say who owns the mapped project: Create = %v, want %v", err, ErrProjectsUnchecked)
	}
	r.svc.Projects = nil
	if err := r.enrollUnder(t, frontContext(t, "service-legion-daemon", "exchange-acme"), launcher, workerPodAccount); !errors.Is(err, ErrProjectsUnchecked) {
		t.Errorf("on a broker that asks Dispatch nothing: Create = %v, want %v", err, ErrProjectsUnchecked)
	}
}

func TestWithTheRoleFrontOffAPodsEnrollmentReadsNoRole(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	r.svc.ServiceFromRoles, r.svc.ExchangeFromRoles = false, false
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	if err := r.enrollUnder(t, frontContext(t, "service-other"), launcher, workerPodAccount); err != nil {
		t.Errorf("Create(a context whose roles name another service and no project) = %v, want an enrollment: the lists decide", err)
	}
	if err := r.enrollUnder(t, frontContext(t, noFrontReading), launcher, otherWorkerAccount); err != nil {
		t.Errorf("Create(a mapped person who is not the project's owner, no reading) = %v, want an enrollment: the lists decide", err)
	}
}

func TestWithTheExchangeFamilyLeftOutAPodsEnrollmentReadsNoProjectRole(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	r.svc.ExchangeFromRoles = false
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	if err := r.enrollUnder(t, frontContext(t, "service-legion-daemon"), launcher, otherWorkerAccount); err != nil {
		t.Errorf("Create(the bound service's role, no project role, a mapped person who is not the owner) = %v, want an enrollment: the exchange list decides the projects", err)
	}
	if err := r.enrollUnder(t, frontContext(t, "service-other"), launcher, workerPodAccount); !errors.Is(err, identity.ErrRoleRefused) {
		t.Errorf("Create(another service's role) = %v, want %v: the services family still decides", err, identity.ErrRoleRefused)
	}
}

func TestUnderTheServicesFamilyAPodNeitherListNamesCarriesTheRolesHeader(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	for _, c := range []struct {
		name  string
		roles []string
		want  error
	}{
		{name: "an empty roles header, a pod of no service", roles: nil},
		{name: "roles of no service", roles: []string{"read-only"}},
		{name: "no roles header", roles: []string{missingRolesHeader}, want: rolefront.ErrMissing},
		{name: "the roles header twice", roles: []string{repeatedRolesHeader}, want: rolefront.ErrRepeated},
		{name: "no reading of the headers", roles: []string{noFrontReading}, want: identity.ErrNoFrontReading},
	} {
		uid := "pod-uid-" + uuid.NewString()
		cred := r.login(t, selfAccount, uid)
		_, err := r.svc.Create(frontContext(t, c.roles...), cred, r.podEnrollment(t, cred, selfAccount, uid))
		switch {
		case c.want == nil && err != nil:
			t.Errorf("%s: Create(a pod enrolling itself) = %v, want an enrollment", c.name, err)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: Create(a pod enrolling itself) = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestWithTheServicesFamilyLeftOutAPodsEnrollmentReadsNoServiceRole(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	r.svc.ServiceFromRoles = false
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	if err := r.enrollUnder(t, frontContext(t, "service-other", "exchange-acme"), launcher, workerPodAccount); err != nil {
		t.Errorf("Create(another service's role, the mapped project's role) = %v, want an enrollment: BROKER_SERVICES decides the service", err)
	}
	if err := r.enrollUnder(t, frontContext(t, "service-legion-daemon"), launcher, workerPodAccount); !errors.Is(err, identity.ErrRoleRefused) {
		t.Errorf("Create(no role of the mapped project) = %v, want %v: the exchange family still decides", err, identity.ErrRoleRefused)
	}
}

// TestUnderTheExchangeFamilyAPodsEnrollmentRecordsTheProjectsItsRolesCovered: a pod whose roles
// cover its entry's project ACME records ACME in enrollments.role_projects and nothing in
// enrollments.projects, which only a person's enrollment fills. A role beyond the entry (jobs-other)
// is not recorded. With the family left out, the same enrollment records null.
func TestUnderTheExchangeFamilyAPodsEnrollmentRecordsTheProjectsItsRolesCovered(t *testing.T) {
	t.Parallel()
	r, _ := newRolesEnrollRig(t)
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")
	recorded := func(t *testing.T, ctx context.Context) (roleProjects, projects []string) {
		t.Helper()
		e, err := r.svc.Create(ctx, launcher, r.podEnrollment(t, launcher, workerPodAccount, "pod-uid-"+uuid.NewString()))
		if err != nil {
			t.Fatalf("Create = %v, want an enrollment", err)
		}
		if err := r.svc.Store.Pool.QueryRow(t.Context(), `select role_projects, projects from enrollments where id=$1`, e.ID.String()).Scan(&roleProjects, &projects); err != nil {
			t.Fatalf("read the enrollment's projects: %v", err)
		}
		return roleProjects, projects
	}
	if roleProjects, projects := recorded(t, frontContext(t, "service-legion-daemon", "exchange-acme", "jobs-other")); !slices.Equal(roleProjects, []string{"ACME"}) || len(projects) != 0 {
		t.Errorf("under the exchange family: role_projects %q, projects %q; want [ACME] and none", roleProjects, projects)
	}
	r.svc.ExchangeFromRoles = false
	if roleProjects, projects := recorded(t, frontContext(t, "service-legion-daemon", "exchange-acme")); roleProjects != nil || len(projects) != 0 {
		t.Errorf("with the exchange family left out: role_projects %q, projects %q; want null and none", roleProjects, projects)
	}
}
