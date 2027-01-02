package tools

import (
	"fmt"
	"slices"
	"strings"
)

// Validate returns each fault of a catalogue of declarations: no declaration at all, a tool with no
// name or declared twice, a step with no name, role, method, path or document, a route in a document
// that does not list its prefix, a step whose writes mark disagrees with its method, a keyless step
// that is no write, a final route that pages by offset or sends next, a declaration with no main
// step, a step built from no earlier step, a guard of no step or with neither a server twin nor a
// notice, a missing or unknown right, a command right that is unknown or equal to its tool's, a
// command path with no words or more than three, a path that two tools claim without disjoint
// targets, an operand with no binding, an argument bound twice, and an example that is missing,
// claimed twice, starts with another path or names none of its command's flag targets.
func Validate(decls []Declaration) []error {
	if len(decls) == 0 {
		return []error{fmt.Errorf("UNKNOWN: the catalogue holds zero declarations, so no declaration was checked")}
	}
	var errs []error
	fault := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	tools := map[string]bool{}
	claims := map[string][]claim{}
	examples := map[string]string{}
	for _, decl := range decls {
		name := decl.Tool
		if name == "" {
			fault("a declaration has no tool name")
			name = "(unnamed)"
		} else if tools[name] {
			fault("%s: declared twice", name)
		}
		tools[name] = true
		if decl.Right == "" {
			fault("%s: declares no right; declare the right its commands need, or %s", name, RightNone)
		} else if !slices.Contains(Rights(), decl.Right) {
			fault("%s: declares the right %q, which is none of %s", name, decl.Right, strings.Join(Rights(), ", "))
		}
		errs = append(errs, validateSteps(name, decl)...)
		for _, cmd := range decl.Commands {
			where := name + " " + strings.Join(cmd.Path, " ")
			switch {
			case len(cmd.Path) == 0:
				fault("%s: a command has no path", name)
				continue
			case len(cmd.Path) > 3:
				fault("%s: the path has more than three words", where)
			}
			key := strings.Join(cmd.Path, " ")
			claims[key] = append(claims[key], claim{tool: name, targets: cmd.Targets})
			errs = append(errs, validateBindings(where, cmd)...)
			if cmd.Right != "" && (cmd.Right == decl.Right || !slices.Contains(Rights(), cmd.Right)) {
				fault("%s: the command's right %q is none of %s other than the declaration's right %q", where, cmd.Right, strings.Join(Rights(), ", "), decl.Right)
			}
			if len(cmd.Examples) == 0 {
				fault("%s: the command has no example", where)
			}
			for _, example := range cmd.Examples {
				if owner, taken := examples[example]; taken {
					fault("%s: the example %q is also an example of %s", where, example, owner)
				}
				examples[example] = where
				if !strings.HasPrefix(example+" ", "dispatch "+key+" ") {
					fault("%s: the example %q does not start with dispatch %s", where, example, key)
				}
				if flags := flagTargets(cmd.Targets); len(flags) > 0 && !slices.ContainsFunc(flags, func(flag string) bool {
					return slices.Contains(strings.Fields(example), flag)
				}) {
					fault("%s: the example %q names none of its targets %s", where, example, strings.Join(flags, ", "))
				}
			}
		}
	}
	for path, all := range claims {
		errs = append(errs, validateClaims(path, all)...)
	}
	return errs
}

type claim struct {
	tool    string
	targets []string
}

func validateSteps(name string, decl Declaration) []error {
	var errs []error
	fault := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if decl.Raw {
		if len(decl.Steps) > 0 {
			fault("%s: a raw tool sends the caller's route and declares no step", name)
		}
		return errs
	}
	if len(decl.Steps) == 0 {
		fault("%s: declares no steps", name)
		return errs
	}
	seen := map[string]bool{}
	var main bool
	for i, step := range decl.Steps {
		where := fmt.Sprintf("%s step %d %q", name, i+1, step.Name)
		if step.Name == "" {
			fault("%s: the step has no name", where)
		} else if seen[step.Name] {
			fault("%s: the step name is declared twice", where)
		}
		switch step.Role {
		case Main:
			main = true
		case Support:
		default:
			fault("%s: the role %q is neither %s nor %s", where, step.Role, Main, Support)
		}
		errs = append(errs, validateRoute(where, step.Route)...)
		if write := step.Route.Method != "GET" && step.Route.Method != "HEAD"; step.Writes != write {
			fault("%s: writes is %t, and a %s step is a write when and only when its method is not GET or HEAD", where, step.Writes, step.Route.Method)
		}
		if step.Keyless && !step.Writes {
			fault("%s: keyless, and the step is no write", where)
		}
		if step.Recipients && !step.Writes {
			fault("%s: asks for recipients, and the step is no write", where)
		}
		for j, final := range step.Final {
			errs = append(errs, validateRoute(fmt.Sprintf("%s final route %d", where, j+1), final)...)
			for _, key := range final.QueryKeys {
				if key == "offset" || key == "next" {
					fault("%s final route %d: the query key %q; a final list takes limit and page_token and names next in its answer (INFRA-2946 R1.4)", where, j+1, key)
				}
			}
		}
		if step.BuiltFrom != "" && !seen[step.BuiltFrom] {
			fault("%s: built from %q, which is no earlier step", where, step.BuiltFrom)
		}
		seen[step.Name] = true
	}
	if !main {
		fault("%s: declares no main step", name)
	}
	for _, guard := range decl.Guards {
		if !seen[guard.Step] {
			fault("%s: the guard %q guards no step of the declaration (%q)", name, guard.Description, guard.Step)
		}
		if guard.ServerTwin == "" && guard.Notice == "" {
			fault("%s: the guard of step %q has neither a server twin nor a notice", name, guard.Step)
		}
	}
	return errs
}

func validateRoute(where string, route Route) []error {
	var errs []error
	if route.Method == "" {
		errs = append(errs, fmt.Errorf("%s: the route has no method", where))
	}
	if route.Path == "" {
		errs = append(errs, fmt.Errorf("%s: the route has no path", where))
		return errs
	}
	var prefix string
	switch route.Document {
	case Public:
		prefix = "/api/v2/"
	case Internal:
		prefix = "/api/internal/"
	case Unlisted:
		prefix = "/api/v1/"
	default:
		return append(errs, fmt.Errorf("%s: the route names the document %q, which is none of %s, %s and %s", where, route.Document, Public, Internal, Unlisted))
	}
	if !strings.HasPrefix(route.Path, prefix) {
		errs = append(errs, fmt.Errorf("%s: the route %s is not listed by the document %s", where, route.Path, route.Document))
	}
	return errs
}

func validateBindings(where string, cmd Command) []error {
	var errs []error
	bound := map[string]bool{}
	bind := func(argument string) {
		if bound[argument] {
			errs = append(errs, fmt.Errorf("%s: the argument %q is bound twice", where, argument))
		}
		bound[argument] = true
	}
	for _, operand := range cmd.Operands {
		if operand.Name == "" || operand.Binding == "" {
			errs = append(errs, fmt.Errorf("%s: the operand %q has no name or no binding", where, operand.Name))
			continue
		}
		bind(operand.Binding)
	}
	fixed := make([]string, 0, len(cmd.Fixed))
	for argument := range cmd.Fixed {
		fixed = append(fixed, argument)
	}
	slices.Sort(fixed)
	for _, argument := range fixed {
		bind(argument)
	}
	return errs
}

func flagTargets(targets []string) []string {
	var flags []string
	for _, target := range targets {
		if strings.HasPrefix(target, "--") {
			flags = append(flags, target)
		}
	}
	return flags
}

func validateClaims(path string, all []claim) []error {
	if len(all) < 2 {
		return nil
	}
	var errs []error
	var defaults []string
	owner := map[string]string{}
	for _, c := range all {
		if len(c.targets) == 0 {
			defaults = append(defaults, c.tool)
		}
		for _, target := range c.targets {
			if first, taken := owner[target]; taken && first != c.tool {
				errs = append(errs, fmt.Errorf("%s: the target %s sends a call to both %s and %s", path, target, first, c.tool))
			}
			owner[target] = c.tool
		}
	}
	if len(defaults) > 1 {
		errs = append(errs, fmt.Errorf("%s: the path is claimed by %s, with no target that tells them apart", path, strings.Join(defaults, " and ")))
	}
	return errs
}
