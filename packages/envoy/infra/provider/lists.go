package provider

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

// knownLengthLists are, by component token, the inputs typed []pulumi.StringInput that a
// consumer's program may send as one output of a whole list: aws:Dispatch's and
// aws:SecretsBroker's subnetIds, which took such a list before they counted their subnets. Their
// names are read from the args types, so a renamed field is followed. aws:NatsService's and
// aws:WebhookListener's subnetIds never took a whole list, and still refuse one.
var knownLengthLists = map[string][]string{
	"envoy-infra:aws:Dispatch":      stringInputLists(aws.DispatchArgs{}),
	"envoy-infra:aws:SecretsBroker": stringInputLists(aws.SecretsBrokerArgs{}),
}

// stringInputLists returns the pulumi names of args' top-level fields typed []pulumi.StringInput.
func stringInputLists(args any) []string {
	t := reflect.TypeOf(args)
	var names []string
	for i := range t.NumField() {
		if t.Field(i).Type == reflect.TypeFor[[]pulumi.StringInput]() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("pulumi"), ",")
			names = append(names, name)
		}
	}
	return names
}

// spreadKnownLists wraps prov's Construct so a known-length list input (knownLengthLists) given
// as one output of a whole list decodes into the list. Pulumi's Go SDK copies such an output into
// a []pulumi.StringInput only element by element, so a list sent whole with a dependency or a
// secret flag (a stack reference's output, another component's) is refused as "expected
// destination type to implement pulumi.Input or pulumi.Output" (SDK v3.268.0 go/pulumi/provider.go,
// copyInputTo). A known list is sent on as its elements, each carrying the list's dependencies and
// secret flag. A list not known until the update, as under a preview that creates what it comes
// from, is refused naming the input, since the component cannot count what it registers per entry.
func spreadKnownLists(prov p.Provider) p.Provider {
	construct := prov.Construct
	prov.Construct = func(ctx context.Context, req p.ConstructRequest) (p.ConstructResponse, error) {
		typ, name := string(req.Urn.Type()), req.Urn.Name()
		lists, ok := knownLengthLists[typ]
		if !ok {
			return construct(ctx, req)
		}
		// A name holding an nkey seed is refused first, with the component's own words
		// (refuseSeededName) and without quoting it: past this point the SDK's input copy, which
		// runs before the component, quotes the name in any refusal of its own.
		if bus.HoldsSeed(name) {
			return p.ConstructResponse{}, fmt.Errorf("%s: %w", typ, core.SeedRefusal("the component's name"))
		}
		for _, input := range lists {
			v, ok := req.Inputs.GetOk(input)
			if !ok {
				continue
			}
			if v.IsComputed() {
				return p.ConstructResponse{}, fmt.Errorf("%s %s: %w", typ, name, core.InputErrorf(input,
					"%s is a list not known until the update, so the component cannot count the entries it registers one resource for: pass one entry per subnet, each a subnet's ID or its output", input))
			}
			if !v.IsArray() || (len(v.Dependencies()) == 0 && !v.Secret()) {
				continue
			}
			req.Inputs = req.Inputs.Set(input, spread(v))
		}
		return construct(ctx, req)
	}
	return prov
}

// spread is list, a known array carrying dependencies or a secret flag, as an array carrying
// neither whose every element carries the list's dependencies besides its own, and is secret when
// the list or the element was.
func spread(list property.Value) property.Value {
	elements := list.AsArray().AsSlice()
	out := make([]property.Value, len(elements))
	for i, e := range elements {
		deps := append(slices.Clone(e.Dependencies()), list.Dependencies()...)
		slices.Sort(deps)
		out[i] = e.WithDependencies(slices.Compact(deps)).WithSecret(e.Secret() || list.Secret())
	}
	return property.New(property.NewArray(out))
}
