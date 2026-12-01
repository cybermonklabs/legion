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
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// hooksKey is `hooks`, the key every refusal of it names, each with the position of the hook in
// the list: `hooks[0].every`.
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
// moves back. PromptFile is kept as a path: this loader reads no hook's file, though the daemon's
// own load reads each role's prompt_file (CheckRolePrompts), and boot reads the words
// (ReadHookPrompt, daemon.readBoot).
type Hook struct {
	Name       string
	On         string   // the event; work_back is the one that ships
	Moves      []string // empty selects every backward move (`moves: any`)
	Every      int
	Roles      []claim.Role
	Prompt     string // the words, inline
	PromptFile string // or the path boot reads them from, resolved against the config directory
	// promptUnshaped is whether the file writes prompt_file in no path's shape (pathShape), so
	// ReadHookPrompt's refusal of the file names the key and never the path. It is judged on the
	// path as written, before settleHooks joins it to the file's directory.
	promptUnshaped bool
}

// DefaultWorkBackPrompt is the words of the one hook a deployment that writes no `hooks:` key
// runs (DefaultHooks). It is prose for the role that reads it, and it asks for one thing: that
// the worker says what is in its way, so the architect can read the answers of the task's workers
// together.
const DefaultWorkBackPrompt = "We read no progress on this issue: its work has gone back the number of times recorded below. Report to the architect what is in your way, in your own words. The architect takes a step back, reads what each of you says, and decides the path. Carry on with the work while you wait, and say so if you read it as on track."

// DefaultHooks is the hook a deployment that names no `hooks:` key runs: every fifth move back of
// any kind puts DefaultWorkBackPrompt in front of the three roles that do the work of a round in
// the default steps, the implementer, the tester and the reviewer, each where the task has a step
// that does its work; each is the agent of the task's step of the role's type, whether that step's
// role is the role itself or a role the deployment or the plan defines (the workflow's fireHook),
// and the reviewer's never the acceptance's. No hook may name the architect: the daemon's own
// wake to an architect is a notice; where the architect does one of those steps itself, the hook
// reaches it there. The answer is a fresh slice, so a caller that sorts or trims it leaves the next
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

// readHooks is `hooks`: a list of mappings, each one hook of the deployment. It answers a pointer
// so that the settle can tell a file that names no key, which runs DefaultHooks(), from one that
// writes `hooks: []`, which runs none. A null key (`hooks:` and nothing under it) is the key
// unset, as every other key of this loader reads a null, so the default stands. A name two hooks
// carry is named as written only where it has a name's shape (nameShape), and by the two hooks'
// places alone otherwise.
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
			// A hook's name is held to no grammar, so one of no name's shape, which can be a token
			// pasted where the name goes, is named by the two places alone.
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

// readHook is one entry of the list, refused naming its position and the member at fault. The
// words are the hook's own (`prompt`) or the file they are read from (`prompt_file`), never both
// and never neither: a hook with no words would fire and say nothing. An `on` that is no event is
// named as written only where it has a key's shape, as every event's name has, and by its line
// otherwise (shapelessWord).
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

// readHookEvery is a hook's `every`: how many moves back of what the hook selects fire it. It is
// required, because a hook that fired on no count would fire on none or on every one, and neither
// is what the operator wrote the key for.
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

// readHookRoles is a hook's `roles`: the roles its words are put in front of, at least one, each
// a role of an issue: a Legion role, or a name of the role grammar (claim.IsRole), which
// checkDeploymentRoleKeys holds to a role of `roles` once every key is read. A name outside the
// grammar (roleWordShape) is refused by its place alone (roleEntryAt), never as written; the
// controller and the sub-owner, names of the grammar that are no role of an issue, are named. The
// architect is refused as a hook's own role (hookRoleRefusal): the daemon's own wake to an architect
// is a notice it writes itself. A Legion role of a step that the hook names can still be the owner's
// work: where the task's step that does that role's work has the key owner (`tester:owner`, say),
// the hook's prompt for that role reaches the owner's architect claim (the workflow's workAgent).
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
		if !claim.IsRole(role) {
			return nil, fmt.Errorf("%s names %q, which is not a Legion role (%s)", key, name, runtime.JoinRoles(claim.Roles))
		}
		if role == claim.RoleArchitect {
			return nil, &hookRoleRefusal{field: key, role: role}
		}
		roles = append(roles, role)
	}
	return roles, nil
}

// hookRoleRefusal is the refusal of a role a hook's `roles` may not name (readHookRoles): field is
// the key that names it, `hooks[<i>].roles`, and role the role it names, the architect. A reader
// that needs either takes it from these fields (errors.As), not from the sentence.
type hookRoleRefusal struct {
	field string
	role  claim.Role
}

func (r *hookRoleRefusal) Error() string {
	return fmt.Sprintf("%s names the %s, which is no hook's own role: the daemon's own wake to an architect is a notice it writes itself", r.field, r.role)
}

// readHookMoves is a hook's `moves`: the moves back it selects, each written "<from>-<to>" as the
// daemon counts them: a move back some task's line makes (plan.CanMoveBack). A task moves back
// by its own order, which need not be today's, so the move back of one task (testing-reviewing,
// where its review comes before its test) is a forward move of another. A step of a role the
// deployment defines runs as step, so a move may leave or reach step, and the move back from one
// such step to another is step-step. A role at two steps of one task moves back from its later
// step to its earlier, the self-pair of the phase it runs as (implementing-implementing, in
// `implementer:a reviewer implementer:a`). A pair of the vocabulary that no line makes as a move
// back is refused, since the hook would never fire, and so is a word that is no pair, retro or
// merging paired with itself among them, that one by its place in the list alone, never as
// written: only a word of the closed set of pairs passes phase.ParsePair, and any other, a token
// pasted there among them, is no word a refusal may print. The key left out, and the word `any`,
// each select every move back, which is the empty list this answers. The empty list in the file
// is refused instead: it selects nothing, so the hook could never fire, and the operator meant
// `any` or meant to name a move.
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
			return nil, fmt.Errorf("%s entry %d is no move the daemon counts: a move is written \"<from>-<to>\", two workflow phases, which differ but in step-step and in a phase a step runs as moved back to itself, which a role at two steps of one task makes", key, index+1)
		}
		if !plan.CanMoveBack(from, to) {
			return nil, fmt.Errorf("%s names %q, which no task's line makes as a move back, so the hook would never fire: retro and merging end every line, in that order; the moves back are read off each task of at most %d steps that Legion takes (plan.MostEnumeratedSteps), and a longer task makes no move back those do not", key, move, plan.MostEnumeratedSteps)
		}
	}
	return moves, nil
}

// settleHooks is `hooks` settled: the list the file names, no hook where it writes the empty
// list, and DefaultHooks() where it names no key at all. Each `prompt_file` is resolved against
// the directory of the file that set it, as `instructions` is (underConfig), and is kept as a
// path: boot reads the words.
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
