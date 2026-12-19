package api

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// CLIInput names an input as an operation reads it on the wire, not by its Go field name.
type CLIInput struct {
	// In locates the input in the path, query or body.
	In RequestPart `json:"in"`
	// Name is the wildcard, query key or JSON member at that location.
	Name string `json:"name"`
}

// CLIFixed gives an input the value that selects this binding, such as the state of a transition.
type CLIFixed struct {
	// CLIInput names the input the command supplies without asking the caller.
	CLIInput
	// Value is the JSON value the command sends, including null if the operation takes it.
	Value any `json:"value"`
}

// CLIBind tells the command how to get one API input from the caller.
type CLIBind struct {
	// CLIInput names the input the command fills.
	CLIInput
	// Item takes the positional ITEM rather than a flag.
	Item bool `json:"item,omitempty"`
	// Flag takes the named flag instead of the positional ITEM.
	Flag string `json:"flag,omitempty"`
}

// CLIVariant distinguishes operations that share a command path.
type CLIVariant struct {
	// TargetFlag selects this operation instead of another on the same path.
	TargetFlag string `json:"target_flag"`
	// Flags lists the flags available for this variant.
	Flags []string `json:"flags"`
	// Output names the output for this variant.
	Output string `json:"output"`
}

// CLICompletion names the operation that supplies completions for an identifier flag.
type CLICompletion struct {
	// Flag is the command flag whose value is completed.
	Flag string `json:"flag"`
	// Operation is the list operation by HTTP method and mounted pattern.
	Operation string `json:"operation"`
}

// CLIBinding is one command that calls the operation bearing this metadata in OpenAPI.
type CLIBinding struct {
	// Path is the space-separated command words, without dispatch, ITEM or flags.
	Path string `json:"path"`
	// Fixed lists the inputs the command sets to select the request it makes.
	Fixed []CLIFixed `json:"fixed,omitempty"`
	// Bind lists the inputs the command takes from its caller.
	Bind []CLIBind `json:"bind,omitempty"`
	// Variant selects one operation when several share the path.
	Variant *CLIVariant `json:"variant,omitempty"`
	// Examples show at least two ways to call the command.
	Examples []string `json:"examples"`
	// Text names the default columns or fields in text output.
	Text []string `json:"text,omitempty"`
	// Complete gives each identifier flag's list operation, where it takes one.
	Complete []CLICompletion `json:"complete,omitempty"`
}

// DataCheck describes a handler's check of the data, which authority alone cannot decide.
type DataCheck struct {
	// Check says what the handler requires of the data.
	Check string `json:"check"`
	// Input names the request input the handler reads to make the check.
	Input CLIInput `json:"input"`
	// Code is the apicode name the operation answers if the check refuses the call.
	Code string `json:"code"`
}

// cliPathUse keeps a previously seen command binding's row and variant for conflict reports.
type cliPathUse struct {
	// row names the operation that declares this binding.
	row string
	// variant selects this binding when it shares the path, or is nil for a standalone command.
	variant *CLIVariant
}

// validateCLIMetadata lists every metadata fault in the mounted table. A /api/v1 mount of the
// same row does not declare a second command; only /api/v2 publishes the metadata.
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

// validCLIPath holds a path to one to three words separated by one ASCII space each.
func validCLIPath(path string) bool {
	fields := strings.Fields(path)
	return len(fields) >= 1 && len(fields) <= 3 && strings.Join(fields, " ") == path
}

// emptyCLIText treats blank metadata the same as metadata with no text at all.
func emptyCLIText(text string) bool { return strings.TrimSpace(text) == "" }

// distinctCLIVariants reports whether exactly one target flag can select either of two bindings
// on the same path.
func distinctCLIVariants(left, right *CLIVariant) bool {
	return left != nil && right != nil && !emptyCLIText(left.TargetFlag) &&
		!emptyCLIText(right.TargetFlag) && left.TargetFlag != right.TargetFlag
}

// cliOperationInputs holds what an operation declares before a binding selects a body arm.
type cliOperationInputs struct {
	// path lists the wildcards the mounted pattern declares.
	path []string
	// query is what a decoded operation takes, beside the common session key.
	query QuerySchema
	// legacyQuery declares the tagged keys of an undecoded operation.
	legacyQuery reflect.Type
	// bodyKind says which body inputs are available beside the selected JSON type's members.
	bodyKind bodyKind
	// discriminator is the input that selects a union arm, or zero for a non-union body.
	discriminator CLIInput
}

// cliInputsOf reads the path and query the same way the OpenAPI emitter does. The query's
// declaration is compiled once per row, so each binding reads the same set of keys.
func cliInputsOf(route apiRoute) (cliOperationInputs, error) {
	inputs := cliOperationInputs{path: openAPIPathParameters(route.Pattern), bodyKind: route.Body.Kind}
	switch route.Body.Kind {
	case bodyStateUnion:
		inputs.discriminator = CLIInput{In: PartBody, Name: "state"}
	case bodyKindUnion:
		if patternNames(route.Pattern, "kind") {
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

// declares reports whether the operation takes the input, including the chosen JSON arm when
// the binding fixes a discriminator. Query and body names must match their wire spelling.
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
			if _, declared := openAPIMultipartSchema["properties"].(map[string]any)[input.Name]; declared {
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

// bodyType is the JSON body type this binding can fill, or nil if it has no typed body.
// For a union, only the fixed discriminator selects an arm's members.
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
