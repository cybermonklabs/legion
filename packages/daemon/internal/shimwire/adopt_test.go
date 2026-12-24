package shimwire

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// validAdopt is an adoption Validate takes.
func validAdopt() LauncherAdopt {
	return LauncherAdopt{
		ID: "a1", Issue: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main", Workspace: "/vws/workspaces/acme/widgets/acme-7",
		InitArgv: []string{"/opt/legion/bin/legion", "workspace-init", "provision"}, InitEnv: []string{"TMPDIR=/tmp"},
		Provision: map[string]string{"LEGION_PROVISION_TOKEN": "t", "ca.crt": "c"},
		Roles:     map[string]LauncherAdoptRole{"architect": {LauncherToken: "l", GH: map[string]string{"acme/hosts.yml": "h", "renames.txt": ""}}},
	}
}

// launcher_adopt and launcher_adopt_result cross the wire as themselves, every member kept.
func TestLauncherAdoptFramesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, frame := range []Frame{validAdopt(), LauncherAdoptResult{ID: "a1", Issue: "ACME-7", OK: true}, LauncherAdoptResult{ID: "a2", Error: "refused"}} {
		line, err := frame.(interface{ MarshalJSON() ([]byte, error) }).MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := Decode(line)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		if !reflect.DeepEqual(decoded, frame) {
			t.Errorf("Decode(%s) = %#v, want %#v", line, decoded, frame)
		}
	}
}

// Validate refuses an adoption the launcher cannot act on before it writes anything, each refusal
// naming the member; the control is the valid adoption, which it takes.
func TestLauncherAdoptValidate(t *testing.T) {
	t.Parallel()
	if err := validAdopt().Validate(); err != nil {
		t.Fatalf("control: a valid adoption = %v", err)
	}
	for name, tc := range map[string]struct {
		edit func(*LauncherAdopt)
		want string
	}{
		"no issue":              {func(f *LauncherAdopt) { f.Issue = "" }, "no issue"},
		"a relative workspace":  {func(f *LauncherAdopt) { f.Workspace = "vws/x" }, "workspace"},
		"no provision command":  {func(f *LauncherAdopt) { f.InitArgv = nil }, "initArgv"},
		"a provision file path": {func(f *LauncherAdopt) { f.Provision["../x"] = "t" }, "provision file name"},
		"a hidden role":         {func(f *LauncherAdopt) { f.Roles[".pool"] = LauncherAdoptRole{LauncherToken: "l"} }, "role"},
		"a role with no token":  {func(f *LauncherAdopt) { f.Roles["tester"] = LauncherAdoptRole{} }, "launcherToken"},
		"a gh path that climbs": {func(f *LauncherAdopt) { f.Roles["architect"].GH["../tester/gh/x"] = "h" }, "gh path"},
		"a gh path not clean":   {func(f *LauncherAdopt) { f.Roles["architect"].GH["acme//hosts.yml"] = "h" }, "gh path"},
		"an absolute gh path":   {func(f *LauncherAdopt) { f.Roles["architect"].GH["/etc/passwd"] = "h" }, "gh path"},
		"no role":               {func(f *LauncherAdopt) { f.Roles = nil }, "no role"},
		"no provision file":     {func(f *LauncherAdopt) { f.Provision = nil }, "no provision file"},
		"no default branch":     {func(f *LauncherAdopt) { f.DefaultBranch = "" }, "defaultBranch"},
		"a workspace not clean": {func(f *LauncherAdopt) { f.Workspace = "/vws/../etc" }, "workspace"},
		"no id":                 {func(f *LauncherAdopt) { f.ID = "" }, "no id"},
		"no repository":         {func(f *LauncherAdopt) { f.Repo = "" }, "no repo"},
	} {
		f := validAdopt()
		tc.edit(&f)
		err := f.Validate()
		if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want a malformed frame naming %q", name, err, tc.want)
		}
	}
}

// A pool hello names no role, and only a pool hello may; the controls are a role's hello and a
// pool hello, each of which Validate takes.
func TestPoolHelloValidate(t *testing.T) {
	t.Parallel()
	role := LauncherHello{Token: "t", Sandbox: "s", Role: "architect", PodUID: "u", LauncherID: "l"}
	pool := LauncherHello{Token: "t", Sandbox: "pool-s-0", PodUID: "u", LauncherID: "l", Pool: true}
	for _, hello := range []LauncherHello{role, pool} {
		if err := hello.Validate(); err != nil {
			t.Errorf("control: %+v = %v", hello, err)
		}
	}
	both := pool
	both.Role = "architect"
	neither := role
	neither.Role = ""
	for name, hello := range map[string]LauncherHello{"a pool hello naming a role": both, "a role hello naming none": neither} {
		if err := hello.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want a malformed frame", name, err)
		}
	}
}
