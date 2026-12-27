package config

import (
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"
)

type Memory struct {
	Mode             ExperimentMode
	ConfigFiles      []string
	InstructionsPath string
}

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
