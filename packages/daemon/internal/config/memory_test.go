package config

import (
	"reflect"
	"strings"
	"testing"
)

func memoryFile(block, extra string) string {
	return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {memory: "+block+"}\n", 1) + extra
}

func kubernetesMemoryFile(block string) string {
	return strings.Replace(kubernetesFile, "  LEGSMOKE: {}\n", "  LEGSMOKE: {memory: "+block+"}\n", 1) + rolePod
}

func TestProjectMemoryCarriesTheModeTheOverlaysAndTheInstructions(t *testing.T) {
	for _, tc := range []struct {
		name, block string
		want        Memory
		word        ExperimentMode
	}{
		{"all three keys", "{mode: on, config_files: [/etc/legion-operator/memory.yml, /etc/legion-operator/memory-extra.yml], instructions: /etc/legion-operator/memory.md}",
			Memory{
				Mode:             ExperimentOn,
				ConfigFiles:      []string{"/etc/legion-operator/memory.yml", "/etc/legion-operator/memory-extra.yml"},
				InstructionsPath: "/etc/legion-operator/memory.md",
			}, ExperimentOn},
		{"no instructions", "{mode: random, config_files: [/etc/legion-operator/memory.yml]}",
			Memory{Mode: ExperimentRandom, ConfigFiles: []string{"/etc/legion-operator/memory.yml"}}, ExperimentRandom},
		{"no mode", "{config_files: [/etc/legion-operator/memory.yml], instructions: /etc/legion-operator/memory.md}",
			Memory{
				ConfigFiles:      []string{"/etc/legion-operator/memory.yml"},
				InstructionsPath: "/etc/legion-operator/memory.md",
			}, ExperimentOff},
		{"the mode alone", "{mode: off}", Memory{Mode: ExperimentOff}, ExperimentOff},
		{"an empty block", "{}", Memory{}, ExperimentOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, memoryFile(tc.block, "")), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			memory := cfg.Projects["DEMO"].Memory
			if !reflect.DeepEqual(memory, tc.want) {
				t.Fatalf("Memory = %+v, want %+v", memory, tc.want)
			}
			if memory.Word() != tc.word {
				t.Errorf("Memory.Word() = %q, want %q", memory.Word(), tc.word)
			}
		})
	}

	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load without the key: %v", err)
	}
	memory := cfg.Projects["DEMO"].Memory
	if !reflect.DeepEqual(memory, Memory{}) || memory.Word() != ExperimentOff {
		t.Errorf("Memory without the key = %+v (word %q), want the zero value, whose word is off", memory, memory.Word())
	}
}

func TestProjectMemoryRefusals(t *testing.T) {
	for _, tc := range []struct{ name, block, extra, want string }{
		{"not a mapping", "[/etc/legion-operator/memory.yml]", "",
			"projects.DEMO.memory must be a mapping"},
		{"an unknown key", "{group: on}", "",
			"unknown key projects.DEMO.memory.group"},
		{"a mode that is no word of the three", "{mode: sometimes, config_files: [/etc/a.yml]}", "",
			`projects.DEMO.memory.mode must be off, on, or random (got "sometimes")`},
		{"a mode that is not a string", "{mode: [on]}", "",
			"projects.DEMO.memory.mode must be a string"},
		{"an empty list", "{mode: on, config_files: []}", "",
			"projects.DEMO.memory.config_files names no overlay: give the project at least one path, or leave it out"},
		{"a list of no strings", "{config_files: [1]}", "",
			"projects.DEMO.memory.config_files must be an array of non-empty strings"},
		{"a relative overlay", "{config_files: [memory.yml]}", "",
			`projects.DEMO.memory.config_files entry 1 must be a clean absolute path: a memory-group role's Oh My Pi reads it from wherever it starts`},
		{"an unclean overlay", "{config_files: [/etc/a.yml, /etc/../etc/memory.yml]}", "",
			`projects.DEMO.memory.config_files entry 2 must be a clean absolute path: a memory-group role's Oh My Pi reads it from wherever it starts`},
		{"the separator", "{config_files: [/etc/a:b.yml]}", "",
			"projects.DEMO.memory.config_files entry 1 holds `:`, which separates the overlays PI_CONFIG_FILES names"},
		{"a duplicate overlay", "{config_files: [/etc/a.yml, /etc/b.yml, /etc/a.yml]}", "",
			"projects.DEMO.memory.config_files names /etc/a.yml twice"},
		{"a relative instructions path", "{instructions: memory.md}", "",
			`projects.DEMO.memory.instructions must be a clean absolute path: the daemon reads it at boot from wherever it starts`},
		{"an unclean instructions path", "{instructions: /etc/../etc/memory.md}", "",
			`projects.DEMO.memory.instructions must be a clean absolute path: the daemon reads it at boot from wherever it starts`},
		{"an instructions path that is not a string", "{instructions: [/etc/memory.md]}", "",
			"projects.DEMO.memory.instructions must be a string"},
		{"a mode with no overlays", "{mode: on, instructions: /etc/legion-operator/memory.md}", "",
			"projects.DEMO.memory is on and names no config_files: a memory-group tree's roles read their memory overlays from that key, so name at least one, or set mode: off"},
		{"a role on claude", "{mode: random, config_files: [/etc/a.yml]}", "worker_backends: {implementer: claude}\n",
			"projects.DEMO.memory names config_files, and worker_backends.implementer is claude, which reads no PI_CONFIG_FILES: put every issue role on omp, or take the overlays out of the block"},
		{"a role an issue's plan defines on claude", "{mode: random, config_files: [/etc/a.yml]}", "worker_backends: {prober: claude}\nmodel_key_command: cat /etc/legion/key\n",
			"projects.DEMO.memory names config_files, and worker_backends.prober is claude, which reads no PI_CONFIG_FILES: put every issue role on omp, or take the overlays out of the block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, memoryFile(tc.block, tc.extra)), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProjectMemoryUnderKubernetesMustBeInTheOperatorsMounts(t *testing.T) {
	for _, tc := range []struct{ name, files, want string }{
		{"the operator's own sub_path mount", "[/etc/legion-operator/overlay.yml]", ""},
		{"an item the directory mount projects", "[/etc/legion-route/roles/fallback.yml]", ""},
		{"a file under a whole secret", "[/etc/legion-creds/anything.yml]", ""},
		{"a file no mount holds", "[/etc/legion-operator/memory.yml]",
			"projects.LEGSMOKE.memory.config_files entry /etc/legion-operator/memory.yml is under no runtime.kubernetes.pod.volume_mounts mount_path: a role's pod and the image probe's see only the image and the operator's mounts, so mount the ConfigMap that holds it there"},
		{"the directory mount itself", "[/etc/legion-route]",
			"projects.LEGSMOKE.memory.config_files entry /etc/legion-route is the mount_path of volume operator-route, which mounts as a directory: name a file in it, or mount the file with sub_path"},
		{"a key the projection leaves out", "[/etc/legion-route/memory.yml]",
			"projects.LEGSMOKE.memory.config_files entry /etc/legion-route/memory.yml is not among the items volume operator-route projects at /etc/legion-route (overlay.yml, roles/fallback.yml): add an item with path memory.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesMemoryFile("{mode: on, config_files: "+tc.files+"}")), noEnv)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("LoadForValidation: %v", err)
			case tc.want == "" && len(cfg.Projects["LEGSMOKE"].Memory.ConfigFiles) != 1:
				t.Fatalf("Memory.ConfigFiles = %v, want the project's one file", cfg.Projects["LEGSMOKE"].Memory.ConfigFiles)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProjectMemoryOffKeepsThePathsItIsGivenAndIsHeldToThem(t *testing.T) {
	block := "{mode: off, config_files: [/etc/legion-operator/memory.yml], instructions: /etc/legion-operator/memory.md}"
	cfg, err := Load(writeConfigFile(t, memoryFile(block, "")), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Memory{
		Mode:             ExperimentOff,
		ConfigFiles:      []string{"/etc/legion-operator/memory.yml"},
		InstructionsPath: "/etc/legion-operator/memory.md",
	}
	if memory := cfg.Projects["DEMO"].Memory; !reflect.DeepEqual(memory, want) {
		t.Fatalf("Memory = %+v, want %+v", memory, want)
	}

	_, err = Load(writeConfigFile(t, memoryFile(block, "worker_backends: {implementer: claude}\n")), noEnv)
	wantErr := "projects.DEMO.memory names config_files, and worker_backends.implementer is claude, which reads no PI_CONFIG_FILES: put every issue role on omp, or take the overlays out of the block"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("Load of an off block naming overlays beside a Claude role = %v, want %q", err, wantErr)
	}
	if _, err := Load(writeConfigFile(t, memoryFile(block, "worker_backends: {controller: claude}\nmodel_key_command: cat /etc/legion/key\n")), noEnv); err != nil {
		t.Fatalf("Load with only the controller on Claude Code, which is given no memory overlay = %v, want it accepted", err)
	}

	_, err = LoadForValidation(writeConfigFile(t, kubernetesMemoryFile("{mode: off, config_files: [/etc/legion-operator/memory.yml]}")), noEnv)
	wantErr = "projects.LEGSMOKE.memory.config_files entry /etc/legion-operator/memory.yml is under no runtime.kubernetes.pod.volume_mounts mount_path: a role's pod and the image probe's see only the image and the operator's mounts, so mount the ConfigMap that holds it there"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("LoadForValidation of an off block outside every mount = %v, want %q", err, wantErr)
	}
}
