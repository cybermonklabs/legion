//go:build testhooks

package api

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type cliPathUse struct {
	row     string
	variant *routing.CLIVariant
}

func validateCLIMetadata(routes []core.ApiRoute) []string {
	var faults []string
	var usedPaths map[string][]cliPathUse
	for _, route := range routes {
		if route.Version != core.ApiV2 || (len(route.CLI) == 0 && len(route.DataChecks) == 0) {
			continue
		}
		name := route.Method + " " + route.Pattern
		fault := func(format string, values ...any) {
			faults = append(faults, name+": "+fmt.Sprintf(format, values...)+".")
		}
		if len(route.CLI) > 0 && route.NoCommand != "" {
			fault("the row states both CLI and NoCommand")
		}
		inputs, err := cliInputsOf(route)
		if err != nil {
			fault("the command query inputs cannot be read: %v", err)
		}
		for _, binding := range route.CLI {
			if !validCLIPath(binding.Path) {
				fault("command path %q must be one to three words separated by one space", binding.Path)
			} else {
				if usedPaths == nil {
					usedPaths = make(map[string][]cliPathUse)
				}
				for _, prior := range usedPaths[binding.Path] {
					if !distinctCLIVariants(prior.variant, binding.Variant) {
						fault("command path %q is also used by %s without distinct, nonempty variant target flags", binding.Path, prior.row)
					}
				}
				usedPaths[binding.Path] = append(usedPaths[binding.Path], cliPathUse{name, binding.Variant})
			}
			if len(binding.Examples) < 2 || slices.ContainsFunc(binding.Examples, emptyCLIText) {
				fault("binding %q must have at least two nonempty examples", binding.Path)
			}
			body := inputs.bodyType(route.Body, binding.Fixed)
			for _, fixed := range binding.Fixed {
				if !inputs.declares(fixed.CLIInput, body) {
					fault("binding %q fixes undeclared %s input %q", binding.Path, fixed.In, fixed.Name)
				} else if fixed.CLIInput == inputs.discriminator {
					arm, text := fixed.Value.(string)
					if _, declared := route.Body.Arms[arm]; !text || !declared {
						fault("binding %q fixes undeclared %s %#v", binding.Path, fixed.Name, fixed.Value)
					}
				}
			}
			for _, bind := range binding.Bind {
				hasFlag := bind.Flag != ""
				if bind.Item == hasFlag || (hasFlag && emptyCLIText(bind.Flag)) {
					fault("binding %q must bind %s input %q to either item or flag", binding.Path, bind.In, bind.Name)
				}
				if !inputs.declares(bind.CLIInput, body) {
					fault("binding %q binds undeclared %s input %q", binding.Path, bind.In, bind.Name)
				}
			}
		}
		if len(route.DataChecks) == 0 {
			continue
		}
		body := inputs.bodyType(route.Body, nil)
		for _, check := range route.DataChecks {
			if emptyCLIText(check.Check) {
				fault("a data check has an empty check")
			}
			if emptyCLIText(check.Code) {
				fault("data check %q has an empty code", check.Check)
			}
			if !inputs.declares(check.Input, body) {
				fault("data check %q reads undeclared %s input %q", check.Check, check.Input.In, check.Input.Name)
			}
		}
	}
	return faults
}

func validCLIPath(path string) bool {
	fields := strings.Fields(path)
	return len(fields) >= 1 && len(fields) <= 3 && strings.Join(fields, " ") == path
}

func emptyCLIText(text string) bool { return strings.TrimSpace(text) == "" }

func distinctCLIVariants(left, right *routing.CLIVariant) bool {
	return left != nil && right != nil && !emptyCLIText(left.TargetFlag) &&
		!emptyCLIText(right.TargetFlag) && left.TargetFlag != right.TargetFlag
}

type cliOperationInputs struct {
	path          []string
	query         routing.QuerySchema
	legacyQuery   reflect.Type
	bodyKind      routing.BodyKind
	discriminator routing.CLIInput
}

func cliInputsOf(route core.ApiRoute) (cliOperationInputs, error) {
	inputs := cliOperationInputs{path: openAPIPathParameters(route.Pattern), bodyKind: route.Body.Kind}
	switch route.Body.Kind {
	case routing.BodyStateUnion:
		inputs.discriminator = routing.CLIInput{In: routing.PartBody, Name: "state"}
	case routing.BodyKindUnion:
		if routing.PatternNames(route.Pattern, "kind") {
			inputs.discriminator = routing.CLIInput{In: routing.PartPath, Name: "kind"}
		} else {
			inputs.discriminator = routing.CLIInput{In: routing.PartBody, Name: "kind"}
		}
	}
	if route.Decoded() {
		query, err := core.CompileV2Query(route.Query)
		inputs.query = query
		return inputs, err
	}
	inputs.legacyQuery = reflect.TypeOf(route.ShapeForAPI().Params)
	return inputs, nil
}

func (inputs cliOperationInputs) declares(input routing.CLIInput, body reflect.Type) bool {
	switch input.In {
	case routing.PartPath:
		return slices.Contains(inputs.path, input.Name)
	case routing.PartQuery:
		if input.Name == "session" {
			return true
		}
		if _, declared := inputs.query.Field(input.Name); declared {
			return true
		}
		if typ := inputs.legacyQuery; typ != nil && typ.Kind() == reflect.Struct {
			for i := range typ.NumField() {
				if key, declared := typ.Field(i).Tag.Lookup("query"); declared && key == input.Name {
					return true
				}
			}
		}
	case routing.PartBody:
		if input == inputs.discriminator {
			return true
		}
		if inputs.bodyKind == routing.BodyUpload && multipartFieldDeclared(input.Name) {
			return true
		}
		if body != nil {
			_, declared := core.MembersDeclaredBy(body)[input.Name]
			return declared
		}
	}
	return false
}

func (inputs cliOperationInputs) bodyType(body routing.RequestBody, fixed []routing.CLIFixed) reflect.Type {
	switch body.Kind {
	case routing.BodyJSON, routing.BodyUpload:
		return reflect.TypeOf(body.Type)
	case routing.BodyStateUnion, routing.BodyKindUnion:
	default:
		return nil
	}
	for _, value := range fixed {
		if value.CLIInput == inputs.discriminator {
			if name, ok := value.Value.(string); ok {
				return body.Arms[name]
			}
			return nil
		}
	}
	return nil
}

func multipartFieldDeclared(name string) bool {
	_, declared := routing.MultipartSchema(false)["properties"].(map[string]any)[name]
	return declared
}
