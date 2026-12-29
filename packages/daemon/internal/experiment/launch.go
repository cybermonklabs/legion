package experiment

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type Arms struct {
	Variants     []runtime.Variant
	Instructions []runtime.VariantInstruction
}

type Launch struct {
	declared  []config.Experiment
	stateDir  string
	namesFile bool
	byIssue   bool
}

func ForLaunch(declared []config.Experiment, stateDir string) Launch {
	namesFile := func(experiment config.Experiment) bool {
		return slices.ContainsFunc(experiment.Variants, func(variant config.Variant) bool {
			return len(variant.ConfigFiles) > 0 || variant.InstructionsPath != ""
		})
	}
	return Launch{
		declared:  declared,
		stateDir:  stateDir,
		namesFile: slices.ContainsFunc(declared, namesFile),
		byIssue:   slices.ContainsFunc(declared, func(e config.Experiment) bool { return e.Unit == config.ExperimentIssue }),
	}
}

func (l Launch) Keys(tree, issue string) []string {
	if !l.namesFile {
		return nil
	}
	keys := []string{tree}
	if l.byIssue && issue != tree {
		keys = append(keys, issue)
	}
	return keys
}

func (l Launch) Arms(recorded map[string][]record.Assignment, tree, issue string, role claim.Role) Arms {
	var arms Arms
	for _, experiment := range l.declared {
		if !experiment.Reaches(role) {
			continue
		}
		unit := tree
		if experiment.Unit == config.ExperimentIssue {
			unit = issue
		}
		rows := recorded[unit]
		var drawn *record.Assignment
		for i := range rows {
			if rows[i].Experiment == experiment.Name {
				drawn = &rows[i]
			}
		}
		if drawn == nil || drawn.Variant == "" {
			continue
		}
		for _, variant := range experiment.Variants {
			if variant.Name != drawn.Variant {
				continue
			}
			arms.Variants = append(arms.Variants, arm(experiment, variant))
			liveTrial := experiment.LiveTrial && experiment.Mode == config.ExperimentHash && experiment.Unit == config.ExperimentIssue &&
				drawn.Mode == string(config.ExperimentHash) && drawn.Unit == string(config.ExperimentIssue) && !drawn.Carried
			if variant.InstructionsPath != "" || liveTrial {
				var path string
				if variant.InstructionsPath != "" {
					path = config.VariantInstructionsFile(l.stateDir, experiment.Name, variant)
				}
				arms.Instructions = append(arms.Instructions, runtime.VariantInstruction{
					Experiment: experiment.Name,
					Arm:        variant.Name,
					Path:       path,
					LiveTrial:  liveTrial,
				})
			}
		}
	}
	return arms
}

func DeclaredVariants(declared []config.Experiment) []runtime.Variant {
	var variants []runtime.Variant
	for _, experiment := range declared {
		for _, variant := range experiment.Variants {
			variants = append(variants, arm(experiment, variant))
		}
	}
	return variants
}

func arm(experiment config.Experiment, variant config.Variant) runtime.Variant {
	return runtime.Variant{
		Experiment:       experiment.Name,
		Name:             variant.Name,
		ConfigFiles:      variant.ConfigFiles,
		ConfigFilesField: variant.ConfigFilesField,
		MemoryBlock:      variant.MemoryBlock,
		Roles:            experiment.Roles,
	}
}
