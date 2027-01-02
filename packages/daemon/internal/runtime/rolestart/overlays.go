package rolestart

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// SettingsOverlaysVariable names a role's Oh My Pi settings overlays, in the order they apply: each
// file wins over the files before it.
const SettingsOverlaysVariable = "PI_CONFIG_FILES"

// MemoryOverlaysField is the configuration key that names the overlays of the memory block's arm.
const MemoryOverlaysField = "memory.config_files"

// ArmOverlaysField is the configuration key that names an experiment arm's overlays.
func ArmOverlaysField(arm runtime.Variant) string {
	if arm.MemoryBlock {
		return MemoryOverlaysField
	}
	return arm.ConfigFilesField
}

// Overlays are the settings overlays that a role's start names after the operator's own, and the
// experiment arms that the start runs with.
//
// Files are the role's own overlays (config role_config_files) and then each arm's, in that order,
// so that an arm's file wins over the role's and the role's over the operator's. Carried are the
// arms whose overlays the start names: the spend attributes report these arms and no other. Whole
// says that Files is the whole value, with none of the operator's overlays before it (a kept pod
// names only what it can show it holds). Unread says that the role's agent reads no overlays, so
// the start names no PI_CONFIG_FILES; LeftOut then names each arm's overlay that the start leaves
// out, as "<key> <file>: <why>", and NotCarried each arm that it therefore does not carry, as
// "<experiment>/<arm>".
type Overlays struct {
	Files      []string
	Carried    []runtime.Variant
	Whole      bool
	Unread     bool
	LeftOut    []string
	NotCarried []string
}

// StartOverlays is what the start of spec names beside the operator's overlays. Oh My Pi and Claude
// Code get the role's own files and then each arm's, and carry every arm. Codex reads no overlays,
// so a Codex start names none and carries only the arms that need no file. roleFiles is config
// role_config_files.
func StartOverlays(spec runtime.SpawnSpec, roleFiles map[claim.Role][]string) Overlays {
	if runtime.Of(spec.Backend) != runtime.BackendCodex {
		return Overlays{Files: slices.Concat(spec.OwnConfigFiles(roleFiles), runtime.VariantOverlays(spec.Variants)), Carried: spec.Variants}
	}
	overlays := Overlays{Unread: true}
	var excluded []string
	for _, arm := range spec.Variants {
		if len(arm.ConfigFiles) == 0 {
			overlays.Carried = append(overlays.Carried, arm)
			continue
		}
		overlays.NotCarried = append(overlays.NotCarried, arm.Experiment+"/"+arm.Name)
		field := ArmOverlaysField(arm)
		for _, file := range arm.ConfigFiles {
			if slices.Contains(excluded, file) {
				continue
			}
			excluded = append(excluded, file)
			overlays.LeftOut = append(overlays.LeftOut, field+" "+file+": Codex does not read "+SettingsOverlaysVariable)
		}
	}
	return overlays
}

// Value is the role's PI_CONFIG_FILES, composed from the operator's own value: the operator's
// files, then Files; Files alone when they are Whole or the operator names none.
func (o Overlays) Value(operator string) string {
	told := strings.Join(o.Files, ":")
	switch {
	case o.Whole, operator == "":
		return told
	case told == "":
		return operator
	default:
		return operator + ":" + told
	}
}

// SpendAttributes is the role's OTEL_RESOURCE_ATTRIBUTES, composed from the operator's own value:
// the operator's attributes, then the start's issue, role, repository and the arms it carries.
func (o Overlays) SpendAttributes(operator string, spec runtime.SpawnSpec) string {
	spec.Variants = o.Carried
	return runtime.SpendResourceAttributes(operator, spec)
}

// OperatorEnvironment is the operator's own variables, NAME=value in order, with PI_CONFIG_FILES and
// OTEL_RESOURCE_ATTRIBUTES composed for the start of spec. A variable the operator sets keeps its
// place; one the operator does not set comes last, and only when its value is not empty.
func (o Overlays) OperatorEnvironment(operator []string, spec runtime.SpawnSpec) []string {
	env := slices.Clone(operator)
	if o.Unread {
		env = slices.DeleteFunc(env, func(pair string) bool { return strings.HasPrefix(pair, SettingsOverlaysVariable+"=") })
	} else {
		env = composeVariable(env, SettingsOverlaysVariable, o.Value)
	}
	return composeVariable(env, runtime.SpendAttributesVariable, func(value string) string {
		return o.SpendAttributes(value, spec)
	})
}

func composeVariable(env []string, name string, compose func(operator string) string) []string {
	at := slices.IndexFunc(env, func(pair string) bool { return strings.HasPrefix(pair, name+"=") })
	operator := ""
	if at >= 0 {
		operator = strings.TrimPrefix(env[at], name+"=")
	}
	switch value := compose(operator); {
	case at >= 0:
		env[at] = name + "=" + value
	case value != "":
		env = append(env, name+"="+value)
	}
	return env
}
