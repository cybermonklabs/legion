package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	option, keeper, err := natscred.FromEnvironment(lookup)
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(nkeySeedFileVariable) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
}

func keepAlongside(keeper natscred.Keeper) nats.Option {
	return func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *nats.Conn) {
			go keeper.Keep(context.Background(), nc)
			if connected != nil {
				connected(nc)
			}
		}
		return nil
	}
}

var HoldsSeed = natscred.HoldsSeed
