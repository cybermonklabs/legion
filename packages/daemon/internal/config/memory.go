package config

import (
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"
)

// Memory is a project's `memory` block, which varies by tree where `role_config_files` varies by
// role: Mode decides each new tree's memory group, as an experiment's mode decides what each new
// unit of it is drawn into — off gives no tree a memory group, on gives every new tree one, and
// random draws for each new tree — which is why it is that one type (ExperimentMode: the block
// is the experiment named memory, Project.ExperimentsDeclared); ConfigFiles are the Oh My Pi
// settings overlays every role of a memory-group tree names in PI_CONFIG_FILES, after the
// operator's own and the role's own (role_config_files); and InstructionsPath is the one markdown
// file the daemon reads at boot, and again at each launch, and appends to every such role's
// system prompt, after the deployment's own instructions. A project whose file names no block is
// off and passes none of the three on; a block at `off` draws no new tree into the memory group,
// and a tree already drawn keeps the files it names.
type Memory struct {
	Mode             ExperimentMode
	ConfigFiles      []string
	InstructionsPath string
}

// Word is the mode as a draw records it: one of the three words, never the empty string a project
// that names no block leaves, so every record of a draw reads back a mode an operator could have
// written and no reader of one needs a fourth name for the absent word.
func (memory Memory) Word() ExperimentMode {
	if memory.Mode == "" {
		return ExperimentOff
	}
	return memory.Mode
}

func readMemory(value *yaml.Node, key string) (Memory, error) {
	if value.Kind != yaml.MappingNode {
		return Memory{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, "projects.<KEY>.memory")
	if err != nil {
		return Memory{}, err
	}
	var memory Memory
	if memory.Mode, err = readMode(fields["mode"], key+".mode", false); err != nil {
		return Memory{}, err
	}
	if files := fields["config_files"]; files != nil {
		if memory.ConfigFiles, err = readOverlayFiles(files, key+".config_files", "a memory-group role's Oh My Pi", "the project"); err != nil {
			return Memory{}, err
		}
	}
	if instructions := fields["instructions"]; instructions != nil {
		if memory.InstructionsPath, err = cleanAbsolutePath(instructions, key+".instructions"); err != nil {
			return Memory{}, err
		}
	}
	return memory, nil
}

func checkMemory(cfg Config) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.Projects)) {
		memory := cfg.Projects[name].Memory
		field := projectField(name, cfg.Projects[name]) + ".memory"
		if memory.Word() != ExperimentOff && len(memory.ConfigFiles) == 0 {
			return fmt.Errorf("%s is %s and names no config_files: a memory-group tree's roles read their memory overlays from that key, so name at least one, or set mode: off", field, memory.Mode)
		}
		if err := checkDeclaredOverlays(cfg, field+".config_files", "the block", memory.ConfigFiles, nil); err != nil {
			return err
		}
	}
	return nil
}
