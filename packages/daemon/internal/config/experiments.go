package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type ExperimentMode string

const (
	ExperimentOff    ExperimentMode = "off"
	ExperimentOn     ExperimentMode = "on"
	ExperimentRandom ExperimentMode = "random"
	ExperimentHash   ExperimentMode = "hash"
)

var memoryModes = []ExperimentMode{ExperimentOff, ExperimentOn, ExperimentRandom}

type ExperimentUnit string

const (
	ExperimentTree  ExperimentUnit = "tree"
	ExperimentIssue ExperimentUnit = "issue"
)

var experimentUnits = []ExperimentUnit{ExperimentTree, ExperimentIssue}

type PlanGroup string

const (
	PlanGroupOwner      PlanGroup = "owner"
	PlanGroupDefault    PlanGroup = "default"
	PlanGroupOwnerAlone PlanGroup = "owner-alone"
)

var planGroups = []PlanGroup{PlanGroupOwner, PlanGroupDefault, PlanGroupOwnerAlone}

var experimentNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

type Experiment struct {
	Name      string
	Mode      ExperimentMode
	StartsAt  time.Time
	EndsAt    time.Time
	Unit      ExperimentUnit
	LiveTrial bool
	Roles     []claim.Role
	OnVariant string
	Variants  []Variant
	place     string
}

func (experiment Experiment) Reaches(role claim.Role) bool {
	return experiment.Roles == nil || slices.Contains(experiment.Roles, role)
}

type Variant struct {
	Name             string
	Weight           int
	ConfigFiles      []string
	InstructionsPath string
	ConfigFilesField string
	MemoryBlock      bool
	Plan             PlanGroup
	place            string
}

const MemoryExperimentName = "memory"

const (
	MemoryVariantMemory = "memory"
	MemoryVariantNone   = "none"
)

var MemoryVariantNames = []string{MemoryVariantMemory, MemoryVariantNone}

func (project Project) ExperimentsDeclared(key string) []Experiment {
	declared := make([]Experiment, 0, len(project.Experiments)+1)
	if project.MemoryIsBlock() {
		memory := project.Memory
		declared = append(declared, Experiment{
			Name:      MemoryExperimentName,
			Mode:      memory.Word(),
			Unit:      ExperimentTree,
			OnVariant: MemoryVariantMemory,
			Variants: []Variant{
				{Name: MemoryVariantMemory, Weight: 1, ConfigFiles: memory.ConfigFiles,
					InstructionsPath: memory.InstructionsPath, ConfigFilesField: key + ".memory.config_files", MemoryBlock: true},
				{Name: MemoryVariantNone, Weight: 1, MemoryBlock: true},
			},
		})
	}
	for _, experiment := range project.Experiments {
		variants := make([]Variant, len(experiment.Variants))
		for i, variant := range experiment.Variants {
			variant.ConfigFilesField = variant.field(experiment.field(key)) + ".config_files"
			variants[i] = variant
		}
		experiment.Variants = variants
		declared = append(declared, experiment)
	}
	return declared
}

func (experiment Experiment) field(key string) string {
	return memberField(key+".experiments", experiment.Name, experiment.place)
}

func (variant Variant) field(experiment string) string {
	return memberField(experiment+".variants", variant.Name, variant.place)
}

func (project Project) MemoryIsBlock() bool {
	return !slices.ContainsFunc(project.Experiments, func(experiment Experiment) bool {
		return experiment.Name == MemoryExperimentName
	})
}

func (experiment Experiment) SetsPlan() bool {
	return slices.ContainsFunc(experiment.Variants, func(variant Variant) bool { return variant.Plan != "" })
}

func (cfg Config) ExperimentsDeclared() []Experiment {
	project := cfg.Projects[cfg.Project]
	return project.ExperimentsDeclared(projectField(cfg.Project, project))
}

func readExperiments(value *yaml.Node, key string) ([]Experiment, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of an experiment's name to its block", key)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	experiments := make([]Experiment, 0, len(value.Content)/2)
	for index := 0; index+1 < len(value.Content); index += 2 {
		keyNode, blockNode := value.Content[index], value.Content[index+1]
		name := keyNode.Value
		if keyNode.Kind != yaml.ScalarNode || !experimentNamePattern.MatchString(name) {
			if !keyShape(name) {
				return nil, fmt.Errorf("%s: an experiment's name must match %s, since it is recorded with every draw it makes", unknownKeyAt(keyNode, key), experimentNamePattern)
			}
			return nil, fmt.Errorf("%s key %q must match %s: an experiment's name is recorded with every draw it makes", key, name, experimentNamePattern)
		}
		place := ""
		if tokenShaped(name) {
			place = fmt.Sprintf("[%d]", index/2)
		}
		if earlier := slices.IndexFunc(experiments, func(e Experiment) bool { return e.Name == name }); earlier >= 0 {
			if place != "" {
				return nil, fmt.Errorf("%s%s names the experiment %s[%d] names: an experiment is named once, since every draw records its name", key, place, key, earlier)
			}
			return nil, fmt.Errorf("%s names %s twice", key, name)
		}
		experiment, err := readExperiment(blockNode, memberField(key, name, place), name)
		if err != nil {
			return nil, err
		}
		experiment.place = place
		experiments = append(experiments, experiment)
	}
	return experiments, nil
}

func readExperiment(value *yaml.Node, key, name string) (Experiment, error) {
	if value.Kind != yaml.MappingNode {
		return Experiment{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, "projects.<KEY>.experiments.<NAME>")
	if err != nil {
		return Experiment{}, err
	}
	experiment := Experiment{Name: name, Mode: ExperimentOff, Unit: ExperimentTree}
	mode, err := readMode(fields["mode"], key+".mode", true)
	if err != nil {
		return Experiment{}, err
	}
	if mode != "" {
		experiment.Mode = mode
	}
	unit, err := stringOf(fields["unit"], key+".unit")
	if err != nil {
		return Experiment{}, err
	}
	if unit != "" {
		if experiment.Unit = ExperimentUnit(unit); !slices.Contains(experimentUnits, experiment.Unit) {
			if !keyShape(unit) {
				return Experiment{}, shapelessWord(lineOf(key+".unit", fields["unit"]), "tree or issue")
			}
			return Experiment{}, fmt.Errorf("%s.unit must be tree or issue (got %q)", key, unit)
		}
	}
	liveTrial, err := readBool(fields["live_trial"], key+".live_trial")
	if err != nil {
		return Experiment{}, err
	}
	if liveTrial != nil && *liveTrial {
		if experiment.Mode != ExperimentHash || experiment.Unit != ExperimentIssue {
			return Experiment{}, fmt.Errorf("%s.live_trial requires mode: hash and unit: issue", key)
		}
		experiment.LiveTrial = true
	}
	if experiment.Mode == ExperimentHash {
		if experiment.Unit != ExperimentIssue {
			return Experiment{}, fmt.Errorf("%s: mode hash requires unit: issue", key)
		}
		if fields["starts_at"] == nil {
			return Experiment{}, fmt.Errorf("%s.starts_at is required in mode hash", key)
		}
	}
	if fields["starts_at"] != nil || fields["ends_at"] != nil {
		if experiment.Unit != ExperimentIssue || (experiment.Mode != ExperimentOn && experiment.Mode != ExperimentHash) {
			return Experiment{}, fmt.Errorf("%s: starts_at and ends_at require unit: issue and mode: on or hash", key)
		}
	}
	if start := fields["starts_at"]; start != nil {
		if experiment.StartsAt, err = readExperimentTimestamp(start, key+".starts_at"); err != nil {
			return Experiment{}, err
		}
	}
	if end := fields["ends_at"]; end != nil {
		if experiment.EndsAt, err = readExperimentTimestamp(end, key+".ends_at"); err != nil {
			return Experiment{}, err
		}
		if experiment.StartsAt.IsZero() || !experiment.EndsAt.After(experiment.StartsAt) {
			return Experiment{}, fmt.Errorf("%s.ends_at must be after starts_at", key)
		}
	}
	if roles := fields["roles"]; roles != nil {
		if experiment.Roles, err = readExperimentRoles(roles, key+".roles"); err != nil {
			return Experiment{}, err
		}
	}
	if experiment.OnVariant, err = stringOf(fields["on_variant"], key+".on_variant"); err != nil {
		return Experiment{}, err
	}
	variants := fields["variants"]
	if variants == nil {
		return Experiment{}, fmt.Errorf("%s.variants is required: an experiment draws among the variants its block lists", key)
	}
	if experiment.Variants, err = readVariants(variants, key+".variants"); err != nil {
		return Experiment{}, err
	}
	if experiment.Mode != ExperimentOff && len(experiment.Variants) == 1 &&
		(experiment.Mode != ExperimentOn || experiment.StartsAt.IsZero()) {
		return Experiment{}, fmt.Errorf("%s is %s and lists one variant: a draw among one arm measures nothing, so list the arm it is compared against, or set mode: off", key, experiment.Mode)
	}
	if experiment.Mode == ExperimentHash {
		const maxHashWeight = 1<<53 - 1
		var total uint64
		for _, variant := range experiment.Variants {
			if uint64(variant.Weight) > maxHashWeight-total {
				return Experiment{}, fmt.Errorf("%s: hash weights must total at most %d", key, maxHashWeight)
			}
			total += uint64(variant.Weight)
		}
	}
	names, listed := variantNames(experiment.Variants), variantsListed(experiment.Variants)
	switch {
	case experiment.Mode == ExperimentOn && experiment.OnVariant == "":
		return Experiment{}, fmt.Errorf("%s is on and names no on_variant: mode on gives every unit one variant, so name the one it gives (%s)", key, listed)
	case experiment.OnVariant != "" && !slices.Contains(names, experiment.OnVariant) && !keyShape(experiment.OnVariant):
		return Experiment{}, fmt.Errorf("%s names no variant of the experiment (%s)", lineOf(key+".on_variant", fields["on_variant"]), listed)
	case experiment.OnVariant != "" && !slices.Contains(names, experiment.OnVariant):
		return Experiment{}, fmt.Errorf("%s.on_variant names %q, which is no variant of the experiment (%s)", key, experiment.OnVariant, listed)
	}
	return experiment, nil
}

func readExperimentTimestamp(node *yaml.Node, key string) (time.Time, error) {
	const layout = "2006-01-02T15:04:05Z"
	at, err := time.Parse(layout, node.Value)
	if node.Kind != yaml.ScalarNode || len(node.Value) != len(layout) || err != nil || at.IsZero() {
		return time.Time{}, fmt.Errorf("%s must be a UTC RFC 3339 timestamp with whole seconds and a Z suffix", key)
	}
	return at, nil
}

func readExperimentRoles(value *yaml.Node, key string) ([]claim.Role, error) {
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a sequence of Legion issue roles, e.g. [planner, implementer]", key)
	}
	if len(value.Content) == 0 {
		return nil, fmt.Errorf("%s names no role: an experiment whose arms reach no launch treats nothing, so name the roles its arms reach, or leave the key out for every role", key)
	}
	roles := make([]claim.Role, 0, len(value.Content))
	for i, entry := range value.Content {
		if entry.Kind != yaml.ScalarNode || !roleWordShape(entry.Value) {
			return nil, roleEntryAt(key, i, "a role's name is")
		}
		role := claim.Role(entry.Value)
		if !slices.Contains(claim.Roles, role) {
			return nil, fmt.Errorf("%s names %q, which is not a Legion issue role (%s)", key, entry.Value, runtime.JoinRoles(claim.Roles))
		}
		if slices.Contains(roles, role) {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func readMode(value *yaml.Node, key string, allowHash bool) (ExperimentMode, error) {
	word, err := stringOf(value, key)
	if err != nil || word == "" {
		return "", err
	}
	mode := ExperimentMode(word)
	if !slices.Contains(memoryModes, mode) && !(allowHash && mode == ExperimentHash) {
		choices := "off, on, or random"
		if allowHash {
			choices = "off, on, random, or hash"
		}
		if !keyShape(word) {
			return "", shapelessWord(lineOf(key, value), choices)
		}
		return "", fmt.Errorf("%s must be %s (got %q)", key, choices, word)
	}
	return mode, nil
}

func readVariants(value *yaml.Node, key string) ([]Variant, error) {
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a sequence of variant blocks", key)
	}
	if len(value.Content) == 0 {
		return nil, fmt.Errorf("%s lists no variant: an experiment draws among the variants its block lists, so give it at least one", key)
	}
	variants := make([]Variant, 0, len(value.Content))
	for index, entry := range value.Content {
		field := variantKey(key, index, entry)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		fields, err := describedMembers(entry, field, "projects.<KEY>.experiments.<NAME>.variants[]")
		if err != nil {
			return nil, err
		}
		variant := Variant{Weight: 1}
		if variant.Name, err = stringOf(fields["name"], field+".name"); err != nil {
			return nil, err
		}
		switch earlier := slices.Index(variantNames(variants), variant.Name); {
		case variant.Name == "":
			return nil, fmt.Errorf("%s names no name: a draw records the variant it drew by name", field)
		case !experimentNamePattern.MatchString(variant.Name):
			return nil, fmt.Errorf("%s must match %s: a draw records the variant it drew by name", wordNamed(field+" name", variant.Name), experimentNamePattern)
		case earlier >= 0 && tokenShaped(variant.Name):
			return nil, fmt.Errorf("%s names the variant %s[%d] names: a draw records the variant it drew by name, so a variant is named once", field, key, earlier)
		case earlier >= 0:
			return nil, fmt.Errorf("%s names %s twice", key, variant.Name)
		case tokenShaped(variant.Name):
			variant.place = fmt.Sprintf("[%d]", index)
		}
		if weight := fields["weight"]; weight != nil {
			read, err := readInt(weight, field+".weight")
			if err != nil {
				return nil, err
			}
			if *read < 1 {
				got := fmt.Sprintf(" (got %d)", *read)
				if tokenShaped(got) {
					got = ""
				}
				return nil, fmt.Errorf("%s.weight must be a whole number above zero%s: a variant of no weight is never drawn, so take it out of the list instead", field, got)
			}
			variant.Weight = *read
		}
		if files := fields["config_files"]; files != nil {
			if variant.ConfigFiles, err = readOverlayFiles(files, field+".config_files", "a role drawn into the variant's Oh My Pi", "the variant"); err != nil {
				return nil, err
			}
		}
		if instructions := fields["instructions"]; instructions != nil {
			if variant.InstructionsPath, err = cleanAbsolutePath(instructions, field+".instructions"); err != nil {
				return nil, err
			}
		}
		plan, err := stringOf(fields["plan"], field+".plan")
		if err != nil {
			return nil, err
		}
		switch variant.Plan = PlanGroup(plan); {
		case plan == "":
		case !slices.Contains(planGroups, variant.Plan) && !keyShape(plan):
			return nil, shapelessWord(lineOf(field+".plan", fields["plan"]), "owner or default")
		case !slices.Contains(planGroups, variant.Plan):
			return nil, fmt.Errorf("%s.plan must be owner or default (got %q)", field, plan)
		case variant.Plan == PlanGroupOwnerAlone:
			return nil, fmt.Errorf("%s.plan is owner-alone: the owner doing the whole issue itself in one step. This release of Legion does not carry it out yet.", field)
		}
		variants = append(variants, variant)
	}
	return variants, nil
}

func variantKey(key string, index int, value *yaml.Node) string {
	for i := 0; i+1 < len(value.Content); i += 2 {
		if value.Content[i].Value != "name" {
			continue
		}
		if name := value.Content[i+1].Value; experimentNamePattern.MatchString(name) && !tokenShaped(name) {
			return key + "." + name
		}
		break
	}
	return fmt.Sprintf("%s[%d]", key, index)
}

func variantsListed(variants []Variant) string {
	listed := make([]string, len(variants))
	for i, variant := range variants {
		listed[i] = variant.Name
		if variant.place != "" {
			listed[i] = "variants" + variant.place
		}
	}
	return strings.Join(listed, ", ")
}

func variantNames(variants []Variant) []string {
	names := make([]string, 0, len(variants))
	for _, variant := range variants {
		names = append(names, variant.Name)
	}
	return names
}

func checkExperimentMemory(experiments []Experiment, blockWritten bool, key string) error {
	index := slices.IndexFunc(experiments, func(e Experiment) bool { return e.Name == MemoryExperimentName })
	if index < 0 {
		return nil
	}
	if blockWritten {
		return fmt.Errorf("%s.memory and %s.experiments.memory are one experiment written twice: the memory block is the experiment named memory, so write the block or the key, not both", key, key)
	}
	if experiments[index].SetsPlan() {
		return fmt.Errorf("%s.experiments.memory names plan: the memory experiment never sets how an issue is done, since a draw of it is the tree's memory group, so take plan out of its variants and set it on an experiment of its own", key)
	}
	names := variantNames(experiments[index].Variants)
	if !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(MemoryVariantNames))) {
		return fmt.Errorf("%s.experiments.memory names the variants %s: its variants must be exactly %s, since a draw of it is served to every pod as the issue state's memoryGroup, whose wire enum is those two words, and a third makes the whole body fail to parse",
			key, variantsListed(experiments[index].Variants), strings.Join(MemoryVariantNames, " and "))
	}
	if unit := experiments[index].Unit; unit != ExperimentTree {
		return fmt.Errorf("%s.experiments.memory is unit %s: its unit must be tree, since a draw of it is served to every pod as the issue state's memoryGroup, memoryDrawMode and memoryDrawnAt, which are the draw of the issue's tree, one answer for every issue of it",
			key, unit)
	}
	return nil
}

func checkExperimentPlans(experiments []Experiment, key string) error {
	for _, experiment := range experiments {
		if !experiment.SetsPlan() {
			continue
		}
		block := experiment.field(key)
		for _, variant := range experiment.Variants {
			if variant.Plan == "" {
				return fmt.Errorf("%s names no plan: each variant of an experiment that sets plan names how its issues are done", variant.field(block))
			}
		}
		if experiment.Unit != ExperimentIssue {
			return fmt.Errorf("%s sets plan and is unit %s: an experiment that sets how an issue is done draws for each issue, so write unit: issue", block, experiment.Unit)
		}
	}
	return nil
}

func checkExperiments(cfg Config) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.Projects)) {
		project := cfg.Projects[name]
		block, field := project.MemoryIsBlock(), projectField(name, project)
		declared := project.ExperimentsDeclared(field)
		if err := checkSpendArms(declared, field); err != nil {
			return err
		}
		setsPlan := ""
		for _, experiment := range declared {
			if experiment.SetsPlan() {
				if setsPlan != "" {
					return fmt.Errorf("%s and %s both set plan: one experiment sets how an issue is done", setsPlan, experiment.field(field))
				}
				setsPlan = experiment.field(field)
			}
			if block && experiment.Name == MemoryExperimentName {
				continue
			}
			for _, variant := range experiment.Variants {
				if err := checkDeclaredOverlays(cfg, variant.ConfigFilesField, "the variant", variant.ConfigFiles, experiment.Roles); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkSpendArms(declared []Experiment, key string) error {
	longest := make([]runtime.Variant, 0, len(declared))
	for _, experiment := range declared {
		arm := runtime.Variant{Experiment: experiment.Name}
		for _, variant := range experiment.Variants {
			if len(variant.Name) > len(arm.Name) {
				arm.Name = variant.Name
			}
		}
		longest = append(longest, arm)
	}
	if n := len(runtime.SpendArmsValue(longest)); n > runtime.SpendAttributeLimit {
		return fmt.Errorf("%s declares experiments whose arms one launch could name in %s in %d characters, over the 255 the agent's telemetry takes: shorten the experiments' or their variants' names, or declare fewer experiments", key, runtime.SpendArmsAttribute, n)
	}
	return nil
}
