package api

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CLIInput is routing.CLIInput: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLIInput = routing.CLIInput

// CLIFixed is routing.CLIFixed: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLIFixed = routing.CLIFixed

// CLIBind is routing.CLIBind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLIBind = routing.CLIBind

// CLIVariant is routing.CLIVariant: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLIVariant = routing.CLIVariant

// CLICompletion is routing.CLICompletion: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLICompletion = routing.CLICompletion

// CLIBinding is routing.CLIBinding: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type CLIBinding = routing.CLIBinding

// DataCheck is routing.DataCheck: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type DataCheck = routing.DataCheck

type cliPathUse struct {
	row     string
	variant *CLIVariant
}

func validateCLIMetadata(routes []apiRoute) []string {
	var faults []string
	var usedPaths map[string][]cliPathUse
	for _, route := range routes {
		if route.Version != apiV2 || (len(route.CLI) == 0 && len(route.DataChecks) == 0) {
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

func distinctCLIVariants(left, right *CLIVariant) bool {
	return left != nil && right != nil && !emptyCLIText(left.TargetFlag) &&
		!emptyCLIText(right.TargetFlag) && left.TargetFlag != right.TargetFlag
}

type cliOperationInputs struct {
	path          []string
	query         QuerySchema
	legacyQuery   reflect.Type
	bodyKind      bodyKind
	discriminator CLIInput
}

func cliInputsOf(route apiRoute) (cliOperationInputs, error) {
	inputs := cliOperationInputs{path: openAPIPathParameters(route.Pattern), bodyKind: route.Body.Kind}
	switch route.Body.Kind {
	case bodyStateUnion:
		inputs.discriminator = CLIInput{In: PartBody, Name: "state"}
	case bodyKindUnion:
		if PatternNames(route.Pattern, "kind") {
			inputs.discriminator = CLIInput{In: PartPath, Name: "kind"}
		} else {
			inputs.discriminator = CLIInput{In: PartBody, Name: "kind"}
		}
	}
	if route.decoded() {
		query, err := compileV2Query(route.Query)
		inputs.query = query
		return inputs, err
	}
	inputs.legacyQuery = reflect.TypeOf(route.shape().Params)
	return inputs, nil
}

func (inputs cliOperationInputs) declares(input CLIInput, body reflect.Type) bool {
	switch input.In {
	case PartPath:
		return slices.Contains(inputs.path, input.Name)
	case PartQuery:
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
	case PartBody:
		if input == inputs.discriminator {
			return true
		}
		if inputs.bodyKind == bodyUpload {
			if _, declared := MultipartSchema(false)["properties"].(map[string]any)[input.Name]; declared {
				return true
			}
		}
		if body != nil {
			_, declared := membersDeclaredBy(body)[input.Name]
			return declared
		}
	}
	return false
}

func (inputs cliOperationInputs) bodyType(body requestBody, fixed []CLIFixed) reflect.Type {
	switch body.Kind {
	case bodyJSON, bodyUpload:
		return reflect.TypeOf(body.Type)
	case bodyStateUnion, bodyKindUnion:
	default:
		return nil
	}
	for _, value := range fixed {
		if value.CLIInput == inputs.discriminator {
			if name, ok := value.Value.(string); ok {
				return reflect.TypeOf(body.Arms[name])
			}
			return nil
		}
	}
	return nil
}
