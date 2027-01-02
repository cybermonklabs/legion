package gcp

import (
	"context"
	"fmt"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
)

var podVolumes = property.PathFromSegments(property.NewSegment("spec"), property.NewSegment("template"), property.NewSegment("spec"), property.NewSegment("volumes"))

func keepFormOfFirstStart(ctx *pulumi.Context, urn string, s clusteredHubSettings) (pulumi.ResourceTransform, error) {
	wanted := s.fileConfigMap != ""
	hook, err := ctx.RegisterResourceHook(urn+"::accounts", func(args *pulumi.ResourceHookArgs) error {
		recorded := resource.FromResourcePropertyMap(args.OldInputs)
		object := fmt.Sprintf("the ConfigMap %s/%s", s.namespace, hubfile.SharedConfigMapName(s.name))
		had, known := sharedConfigMapHasAccounts(recorded)
		if string(args.Type) == statefulSetType {
			object = fmt.Sprintf("the StatefulSet %s/%s", s.namespace, s.name)
			had, known = statefulSetHasAccounts(recorded)
		}
		const rule = "a hub has its accounts from its first start or never"
		var problem string
		switch {
		case !known:
			problem = fmt.Sprintf("Pulumi's record of %s does not show whether this hub runs with accounts, and %s", object, rule)
		case wanted && !had:
			problem = fmt.Sprintf("Pulumi's record of %s shows this hub without accounts, and this deploy would give it some: %s. To have accounts, make a new hub, and unset accountLayout here only where this hub's servers run without accounts. Where they run with accounts and %s still holds auth.conf, do not unset it, and follow the guide", object, rule, hubfile.SharedConfigMapName(s.name))
		case had && !wanted:
			problem = fmt.Sprintf("this hub runs with accounts, as Pulumi's record of %s shows, and this deploy would take them away: %s, so set accountLayout again", object, rule)
		default:
			return nil
		}
		return fmt.Errorf("accountLayout: %s (docs/nats-hub.md, \"A file with accounts comes by a restart\")", problem)
	}, &pulumi.ResourceHookOptions{OnDryRun: true})
	if err != nil {
		return nil, err
	}
	return func(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
		if args.Type != statefulSetType && !isSharedConfigMap(args, s) {
			return nil
		}
		return bindHooks(args, func(hooks *pulumi.ResourceHookBinding) {
			hooks.BeforeUpdate = append([]*pulumi.ResourceHook{hook}, hooks.BeforeUpdate...)
		})
	}, nil
}

func isSharedConfigMap(args *pulumi.ResourceTransformArgs, s clusteredHubSettings) bool {
	return args.Type == configMapType && args.Name == s.name+":"+s.namespace+"/"+hubfile.SharedConfigMapName(s.name)
}

func sharedConfigMapHasAccounts(recorded property.Map) (accounts, known bool) {
	data := recorded.Get("data")
	if !data.IsMap() {
		return false, false
	}
	_, shared := data.AsMap().GetOk(clusteredHubAuthConf)
	return !shared, true
}

func statefulSetHasAccounts(recorded property.Map) (accounts, known bool) {
	volumes, err := podVolumes.Get(property.New(recorded))
	if err != nil || !volumes.IsArray() {
		return false, false
	}
	for _, volume := range volumes.AsArray().All {
		if !volume.IsMap() {
			return false, false
		}
		if name := volume.AsMap().Get("name"); name.IsString() && name.AsString() == hubfile.OwnVolume {
			return true, true
		}
	}
	return false, true
}

func urnOf(ctx *pulumi.Context, comp pulumi.Resource) (string, error) {
	known, err := internals.UnsafeAwaitOutput(ctx.Context(), comp.URN())
	if err != nil {
		return "", err
	}
	urn, _ := known.Value.(pulumi.URN)
	if urn == "" {
		return "", fmt.Errorf("%s: Pulumi gives this component no URN, and its hooks have their names from it", clusteredHubType)
	}
	return string(urn), nil
}

func bindHooks(args *pulumi.ResourceTransformArgs, bind func(*pulumi.ResourceHookBinding)) *pulumi.ResourceTransformResult {
	opts, hooks := args.Opts, pulumi.ResourceHookBinding{}
	if opts.Hooks != nil {
		hooks = *opts.Hooks
	}
	bind(&hooks)
	opts.Hooks = &hooks
	return &pulumi.ResourceTransformResult{Props: args.Props, Opts: opts}
}
