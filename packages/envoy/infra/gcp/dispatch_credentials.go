package gcp

import (
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

func refuseDispatchNATSCredential(args *DispatchArgs) error {
	if args.NatsAudience == "" {
		if args.NatsSeedSecret == nil {
			return core.InputErrorf("natsSeedSecret", "natsSeedSecret is required unless natsAudience is set")
		}
		return nil
	}
	if args.NatsSeedSecret != nil {
		return core.InputErrorf("natsAudience", "natsAudience is set beside natsSeedSecret: the app and the listener each connect to NATS as one identity, "+
			"the projected ServiceAccount token for natsAudience or the seed's user, and with natsAudience nothing of the seed is mounted or granted; unset natsSeedSecret, or natsAudience")
	}
	if err := core.RefuseNativeNATSURLLogins(args.NativeNatsUrls); err != nil {
		return err
	}
	return checkNatsAudience("natsAudience", args.NatsAudience)
}

type dispatchNATSCredential struct {
	env                       corev1.EnvVarArgs
	volume                    corev1.VolumeArgs
	seeded                    bool
	appGrants, listenerGrants []pulumi.Resource
	listenerUID               pulumi.StringOutput
}

func newDispatchNATSCredential(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, secrets dispatchMountedSecrets, cloud *dispatchCluster, database *dispatchDatabase,
	appUID pulumi.StringOutput, listenerAccount *corev1.ServiceAccount,
) (dispatchNATSCredential, error) {
	var nats dispatchNATSCredential
	seed, seeded := secrets.byVolume(natsSeedFile)
	if !seeded {
		nats.env, nats.volume = natsTokenCredential(s.natsAudience)
		nats.listenerUID = pulumi.String("").ToStringOutput()
		return nats, nil
	}
	listenerName := s.hostname + "-listener"
	nats.env = natsSeedEnv()
	nats.volume = seed.csiVolume(s)
	nats.seeded = true
	nats.listenerUID = dispatchServiceAccountUID(ctx, dispatchType+" "+name, listenerName, listenerAccount)
	if s.natsSeedGrantsByName {
		nats.appGrants = append(nats.appGrants, database.seedAccessor)
		nats.listenerGrants = append(nats.listenerGrants, database.listenerSeedAccessor)
	}
	if s.natsSeedGrantsByUID {
		appGrantByUID, err := newDispatchSeedGrantByUID(ctx, comp, name, args, cloud, database, s.hostname, appUID)
		if err != nil {
			return dispatchNATSCredential{}, err
		}
		listenerGrantByUID, err := newDispatchSeedGrantByUID(ctx, comp, name, args, cloud, database, listenerName, nats.listenerUID)
		if err != nil {
			return dispatchNATSCredential{}, err
		}
		nats.appGrants = append(nats.appGrants, appGrantByUID)
		nats.listenerGrants = append(nats.listenerGrants, listenerGrantByUID)
	}
	return nats, nil
}
