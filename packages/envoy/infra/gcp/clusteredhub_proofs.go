package gcp

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/accountgate"
)

type hubHooks struct{ statefulSet, listener *pulumi.ResourceHook }

func newHubHooks(ctx *pulumi.Context, name string, s clusteredHubSettings, kubeconfig pulumi.StringInput) (h hubHooks, err error) {
	accounts, err := accountgate.AccountsOf([]byte(s.authConf))
	if err != nil {
		return hubHooks{}, err
	}
	hook := func(of string, run func(kubeconfig string) error) (*pulumi.ResourceHook, error) {
		return ctx.RegisterResourceHook(clusteredHubType+"::"+name+"::"+of, func(*pulumi.ResourceHookArgs) error {
			known, err := internals.UnsafeAwaitOutput(ctx.Context(), kubeconfig.ToStringOutput())
			if err != nil {
				return err
			}
			text, ok := known.Value.(string)
			if !ok {
				return fmt.Errorf("the kubeconfig of %s is not known, so the proofs of its accounts cannot be read", name)
			}
			return run(text)
		}, nil)
	}
	streams := func(string) error { return nil }
	if s.fileConfigMap != "" && s.listener != nil && !s.listener.streamsOperatorMade {
		streams = onceInADeploy(func(kubeconfig string) error {
			return accountgate.ListenerMayMakeStreams(ctx.Context(), kubeconfig, s.namespace, s.name, clock.Real())
		})
		if h.listener, err = hook("streams", streams); err != nil {
			return hubHooks{}, err
		}
	}
	h.statefulSet, err = hook("proofs", func(kubeconfig string) error {
		if err := streams(kubeconfig); err != nil {
			return err
		}
		return accountgate.Withdraw(ctx.Context(), kubeconfig, s.namespace, s.name, accounts, clock.Real())
	})
	return h, err
}

// onceInADeploy keeps the first answer of ask for the hooks of one deploy: the StatefulSet's takes away the
// proof that the answer rests on.
func onceInADeploy(ask func(kubeconfig string) error) func(kubeconfig string) error {
	var once sync.Once
	var answer error
	return func(kubeconfig string) error {
		once.Do(func() { answer = ask(kubeconfig) })
		return answer
	}
}

func (h hubHooks) beforeTheStatefulSet() pulumi.ResourceTransform {
	return func(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
		if args.Type != statefulSetType {
			return nil
		}
		opts, hooks := args.Opts, pulumi.ResourceHookBinding{}
		if opts.Hooks != nil {
			hooks = *opts.Hooks
		}
		hooks.BeforeCreate = append(slices.Clone(hooks.BeforeCreate), h.statefulSet)
		hooks.BeforeUpdate = append(slices.Clone(hooks.BeforeUpdate), h.statefulSet)
		opts.Hooks = &hooks
		return &pulumi.ResourceTransformResult{Props: args.Props, Opts: opts}
	}
}

func (h hubHooks) beforeTheListener() pulumi.ResourceOption {
	hooks := &pulumi.ResourceHookBinding{}
	if h.listener != nil {
		hooks.BeforeCreate = []*pulumi.ResourceHook{h.listener}
		hooks.BeforeUpdate = []*pulumi.ResourceHook{h.listener}
	}
	return pulumi.ResourceHooks(hooks)
}
