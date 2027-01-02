package config

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestRoleConfigFilesGiveEachRoleItsOwnOverlays(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+"controller: daemon\nrole_config_files:\n"+
		"  implementer: [/etc/legion-operator/fallback.yml, /etc/legion-operator/implementer.yml]\n"+
		"  controller: [/etc/legion-operator/fallback.yml]\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := map[claim.Role][]string{
		claim.RoleImplementer: {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/implementer.yml"},
		claim.RoleController:  {"/etc/legion-operator/fallback.yml"},
	}
	if !reflect.DeepEqual(cfg.RoleConfigFiles, want) {
		t.Errorf("RoleConfigFiles = %v, want %v", cfg.RoleConfigFiles, want)
	}

	cfg, err = Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load without the key: %v", err)
	}
	if cfg.RoleConfigFiles != nil {
		t.Errorf("RoleConfigFiles without the key = %v, want nil", cfg.RoleConfigFiles)
	}
}

func TestRoleConfigFilesRefusals(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"not a mapping", "role_config_files: [/etc/a.yml]\n",
			"role_config_files must be a mapping of a role to the absolute paths of its Oh My Pi overlays, e.g. {implementer: [/etc/legion-operator/fallback.yml]}"},
		{"an unknown role", "role_config_files: {coder: [/etc/a.yml]}\n",
			`role_config_files names "coder", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
		{"a role named twice", "role_config_files: {tester: [/etc/a.yml], tester: [/etc/b.yml]}\n",
			"role_config_files names tester twice"},
		{"an empty list", "role_config_files: {tester: []}\n",
			"role_config_files.tester names no overlay: give the role at least one path, or leave it out"},
		{"a list of no strings", "role_config_files: {tester: [1]}\n",
			"role_config_files.tester must be an array of non-empty strings"},
		{"a relative path", "role_config_files: {tester: [overlay.yml]}\n",
			`role_config_files.tester entry 1 must be a clean absolute path: the role's Oh My Pi reads it from wherever it starts`},
		{"an unclean path", "role_config_files: {tester: [/etc/a.yml, /etc/../etc/a.yml]}\n",
			`role_config_files.tester entry 2 must be a clean absolute path: the role's Oh My Pi reads it from wherever it starts`},
		{"the separator", "role_config_files: {tester: [/etc/a:b.yml]}\n",
			"role_config_files.tester entry 1 holds `:`, which separates the overlays PI_CONFIG_FILES names"},
		{"a duplicate", "role_config_files: {tester: [/etc/a.yml, /etc/b.yml, /etc/a.yml]}\n",
			"role_config_files.tester names /etc/a.yml twice"},
		{"the controller under controller: operator", "role_config_files: {controller: [/etc/a.yml]}\n",
			"role_config_files.controller gives overlays to the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key"},
		{"a role on claude", "worker_backends: {implementer: claude}\nrole_config_files: {implementer: [/etc/a.yml]}\n",
			"role_config_files.implementer names Oh My Pi overlays, and worker_backends.implementer is claude, which reads none: drop the role from one of the two"},
		{"an overlay every pane names", "runtime: {tmux: {pi_config_files: [/etc/legion-operator/overlay.yml]}}\nrole_config_files: {tester: [/etc/legion-operator/overlay.yml]}\n",
			"role_config_files.tester entry /etc/legion-operator/overlay.yml is already every role's overlay (runtime.tmux.pi_config_files): name only what this role adds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}
