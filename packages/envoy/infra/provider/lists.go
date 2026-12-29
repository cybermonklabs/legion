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

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

var knownLengthLists = map[string][]string{
	"envoy-infra:aws:Dispatch":      stringInputLists(aws.DispatchArgs{}),
	"envoy-infra:aws:SecretsBroker": stringInputLists(aws.SecretsBrokerArgs{}),
}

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

func spreadKnownLists(prov p.Provider) p.Provider {
	construct := prov.Construct
	prov.Construct = func(ctx context.Context, req p.ConstructRequest) (p.ConstructResponse, error) {
		typ, name := string(req.Urn.Type()), req.Urn.Name()
		lists, ok := knownLengthLists[typ]
		if !ok {
			return construct(ctx, req)
		}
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
