package gcp

import (
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

func refuseDispatchNATSCredential(args *DispatchArgs) error {
	if args.NatsAudience == "" {
		return core.InputErrorf("natsAudience", "natsAudience is required: the listener signs in to NATS by the projected token of its own ServiceAccount, never by natsSeedSecret, "+
			"because its rights differ from Dispatch's: it asks the role service who holds each role, which Dispatch's user may not; "+
			"set natsAudience to the audience that the hub's NATS auth service accepts, and add the entry %s/%s/* there for the ServiceAccount %s-listener",
			natsgrant.KindDispatchListener, args.Hostname, args.Hostname)
	}
	return checkNatsAudience("natsAudience", args.NatsAudience)
}

type dispatchNATSCredential struct {
	env    corev1.EnvVarArgs
	volume corev1.VolumeArgs
	seeded bool
	grants []pulumi.Resource
}

func newDispatchAppNATSCredential(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, secrets dispatchMountedSecrets, cloud *dispatchCluster, database *dispatchDatabase,
	appUID pulumi.StringOutput,
) (dispatchNATSCredential, error) {
	seed, seeded := secrets.byVolume(natsSeedFile)
	if !seeded {
		env, volume := natsTokenCredential(s.natsAudience)
		return dispatchNATSCredential{env: env, volume: volume}, nil
	}
	nats := dispatchNATSCredential{env: natsSeedEnv(), volume: seed.csiVolume(s), seeded: true}
	if s.natsSeedGrantsByName {
		nats.grants = append(nats.grants, database.seedAccessor)
	}
	if s.natsSeedGrantsByUID {
		grantByUID, err := newDispatchSeedGrantByUID(ctx, comp, name, args, s, cloud, database, appUID)
		if err != nil {
			return dispatchNATSCredential{}, err
		}
		nats.grants = append(nats.grants, grantByUID)
	}
	return nats, nil
}
