package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const hooksKey = "hooks"

// HookEventWorkBack is the one event that ships: the work of an issue went back a phase, which
// the daemon counts by its `<from>-<to>` pair (phase.MovePairs).
const HookEventWorkBack = "work_back"

// HookEvents are the events a hook's `on` may name: the daemon's own set of events, which the
// loader refuses anything outside of. The documentation lists the same set, so the two are read
// together. A new event here is a change to Legion, which the daemon must raise and the
// documentation must name; a new hook is a deployment's own edit of its `legion.yaml`, which
// needs no change to this list.
var HookEvents = []string{HookEventWorkBack}

// Hook is one entry of `hooks`, the deployment's own prompt in front of named roles every Every
// moves back. PromptFile is kept as a path: this loader reads no file it names, and boot reads
// the words (ReadHookPrompt, daemon.readBoot).
type Hook struct {
	Name           string
	On             string
	Moves          []string
	Every          int
	Roles          []claim.Role
	Prompt         string
	PromptFile     string
	promptUnshaped bool
}

// DefaultWorkBackPrompt is the words of the one hook a deployment that writes no `hooks:` key
// runs (DefaultHooks). It is prose for the role that reads it, and it asks for one thing: that
// the worker says what is in its way, so the architect can read all three answers together.
const DefaultWorkBackPrompt = "We read no progress on this issue: its work has gone back the number of times recorded below. Report to the architect what is in your way, in your own words. The architect takes a step back, reads what each of you says, and decides the path. Carry on with the work while you wait, and say so if you read it as on track."

// DefaultHooks is the hook a deployment that names no `hooks:` key runs: every fifth move back of
// any kind puts DefaultWorkBackPrompt in front of the three roles that do the work of a round.
// The architect is not among them, and no hook may name it: the daemon's own wake to an architect
// is a notice. The answer is a fresh slice, so a caller that sorts or trims it leaves the next
// caller's answer whole.
func DefaultHooks() []Hook {
	return []Hook{{
		Name:   "work-back",
		On:     HookEventWorkBack,
		Every:  5,
		Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer},
		Prompt: DefaultWorkBackPrompt,
	}}
}

func readHooks(value *yaml.Node, key string) (*[]Hook, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	hooks := make([]Hook, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		hook, err := readHook(entry, field)
		if err != nil {
			return nil, err
		}
		for earlier, named := range hooks {
			if named.Name != hook.Name {
				continue
			}
			if !nameShape(hook.Name) {
				return nil, fmt.Errorf("%s.name is the name %s[%d] already carries: a hook is named once, and its name is what every prompt it publishes carries",
					field, key, earlier)
			}
			return nil, fmt.Errorf("%s.name is %q, which %s[%d] already carries: a hook is named once, and its name is what every prompt it publishes carries",
				field, hook.Name, key, earlier)
		}
		hooks = append(hooks, hook)
	}
	return &hooks, nil
}

func readHook(entry *yaml.Node, field string) (Hook, error) {
	if entry.Kind != yaml.MappingNode {
		return Hook{}, fmt.Errorf("%s must be a mapping", field)
	}
	fields, err := describedMembers(entry, field, hooksKey+"[]")
	if err != nil {
		return Hook{}, err
	}
	var hook Hook
	if hook.Name, err = requiredString(fields["name"], field+".name", ": the hook's own name, which every prompt it publishes carries"); err != nil {
		return Hook{}, err
	}
	if hook.On, err = requiredString(fields["on"], field+".on", ": the event the hook stands on"); err != nil {
		return Hook{}, err
	}
	if !slices.Contains(HookEvents, hook.On) {
		if !keyShape(hook.On) {
			return Hook{}, shapelessWord(lineOf(field+".on", fields["on"]), "an event the daemon has ("+strings.Join(HookEvents, ", ")+")")
		}
		return Hook{}, fmt.Errorf("%s.on is %q, which is no event the daemon has (%s)", field, hook.On, strings.Join(HookEvents, ", "))
	}
	if hook.Every, err = readHookEvery(fields["every"], field); err != nil {
		return Hook{}, err
	}
	if hook.Roles, err = readHookRoles(fields["roles"], field); err != nil {
		return Hook{}, err
	}
	if hook.Moves, err = readHookMoves(fields["moves"], field); err != nil {
		return Hook{}, err
	}
	if hook.Prompt, err = optionalString(fields["prompt"], field+".prompt"); err != nil {
		return Hook{}, err
	}
	if hook.PromptFile, err = optionalString(fields["prompt_file"], field+".prompt_file"); err != nil {
		return Hook{}, err
	}
	hook.promptUnshaped = hook.PromptFile != "" && !pathShape(hook.PromptFile)
	switch {
	case hook.Prompt != "" && hook.PromptFile != "":
		return Hook{}, fmt.Errorf("%s names prompt and prompt_file: the hook's words are written in the key, or read from a file, never both", field)
	case hook.Prompt == "" && hook.PromptFile == "":
		return Hook{}, fmt.Errorf("%s names neither prompt nor prompt_file: a hook carries the words it puts in front of its roles", field)
	}
	return hook, nil
}

func readHookEvery(value *yaml.Node, field string) (int, error) {
	every, err := readInt(value, field+".every")
	if err != nil || (every != nil && *every < 1) {
		return 0, fmt.Errorf("%s.every must be a positive whole number: the hook fires on every nth move back it selects", field)
	}
	if every == nil {
		return 0, fmt.Errorf("%s.every is required: the hook fires on every nth move back it selects", field)
	}
	return *every, nil
}

func readHookRoles(value *yaml.Node, field string) ([]claim.Role, error) {
	key := field + ".roles"
	if value == nil {
		return nil, errors.New(key + " is required: the hook puts its words in front of the roles it names")
	}
	named, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	if len(named) == 0 {
		return nil, errors.New(key + " names no role: the hook puts its words in front of the roles it names")
	}
	roles := make([]claim.Role, 0, len(named))
	for index, name := range named {
		if !roleWordShape(name) {
			return nil, roleEntryAt(key, index, "a role's name is")
		}
		role := claim.Role(name)
		if role == claim.RoleArchitect {
			return nil, &hookRoleRefusal{field: key, role: role}
		}
		roles = append(roles, role)
	}
	return roles, nil
}

type hookRoleRefusal struct {
	field string
	role  claim.Role
}

func (r *hookRoleRefusal) Error() string {
	return fmt.Sprintf("%s names the %s, which no hook writes to: the daemon's own wake to an architect is a notice", r.field, r.role)
}

func readHookMoves(value *yaml.Node, field string) ([]string, error) {
	key := field + ".moves"
	if value == nil {
		return nil, nil
	}
	if value.Kind == yaml.ScalarNode {
		if value.Value == "any" {
			return nil, nil
		}
		return nil, fmt.Errorf("%s must be an array of the moves back it selects, or the word any", key)
	}
	moves, err := readStrings(value, key)
	if err != nil {
		return nil, fmt.Errorf("%s must be an array of the moves back it selects, or the word any", key)
	}
	if len(moves) == 0 {
		return nil, fmt.Errorf("%s names no move back: write any, or leave the key out, to select every move back", key)
	}
	for index, move := range moves {
		from, to, ok := phase.ParsePair(move)
		if !ok {
			return nil, fmt.Errorf("%s entry %d is no move the daemon counts: a move is written \"<from>-<to>\", two workflow phases, which differ but in step-step", key, index+1)
		}
		if why := plan.MoveBackRefusal(from, to); why != "" {
			return nil, fmt.Errorf("%s names %q, which no task's line makes as a move back, so the hook would never fire: %s", key, move, why)
		}
	}
	return moves, nil
}

func settleHooks(named *[]Hook, configDir string) []Hook {
	if named == nil {
		return DefaultHooks()
	}
	hooks := *named
	for index := range hooks {
		if hooks[index].PromptFile != "" {
			hooks[index].PromptFile = underConfig(hooks[index].PromptFile, configDir)
		}
	}
	return hooks
}
