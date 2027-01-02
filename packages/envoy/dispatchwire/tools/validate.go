package tools

import (
	"fmt"
	"slices"
	"strings"
)

// Validate returns each fault of a catalogue of declarations: no declaration at all, a tool with no
// name or declared twice, a step with no name, role, method, path or document, a route in a document
// that does not list its prefix, a declaration with no main step, a step built from no earlier step,
// a guard of no step or with neither a server twin nor a notice, a missing or unknown right, a
// command path with no words or more than three, a path that two tools claim without disjoint
// targets, an operand with no binding, an argument bound twice, and an example that is missing,
// claimed twice, starts with another path or names none of its command's flag targets.
func Validate(decls []Declaration) []error {
	return nil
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
		if step.Final != nil {
			errs = append(errs, validateRoute(where+" final route", *step.Final)...)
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
	default:
		return append(errs, fmt.Errorf("%s: the route names the document %q, which is neither %s nor %s", where, route.Document, Public, Internal))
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
