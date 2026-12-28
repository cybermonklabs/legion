package gcp

import (
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const (
	natsCredentialDir = "/var/run/secrets/envoy"
	natsSeedFile      = "nats-seed"
	natsTokenFile     = "nats-token"
	natsTokenSeconds  = 3600
)

func natsTokenCredential(audience string) (corev1.EnvVarArgs, corev1.VolumeArgs) {
	return valueEnv(bus.ServiceTokenFileEnvVar, natsCredentialDir+"/"+natsTokenFile),
		corev1.VolumeArgs{Name: pulumi.String(natsTokenFile), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
				Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(natsTokenSeconds), Path: pulumi.String(natsTokenFile),
			}},
		}}}
}

func natsSeedEnv() corev1.EnvVarArgs {
	return valueEnv("NATS_NKEY_SEED_FILE", natsSeedPath)
}

const natsSeedPath = natsCredentialDir + "/" + natsSeedFile

const seedStatScript = `printf 'seed-stat reader uid=%s groups=%s\n' "$(id -u)" "$(id -G)"; ` +
	`for path do stat -L -c 'seed-stat path=%n type=%F uid=%u gid=%g mode=%a' "$path" 2>/dev/null || printf 'seed-stat path=%s stat=failed\n' "$path"; done; exit 0`

func seedStatContainer(reader corev1.ContainerArgs, seed corev1.VolumeMountArgs) corev1.ContainerArgs {
	return corev1.ContainerArgs{
		Name:            pulumi.String("seed-stat"),
		Image:           reader.Image,
		Command:         pulumi.ToStringArray([]string{"/bin/sh", "-c", seedStatScript, "seed-stat", natsSeedPath}),
		Resources:       reader.Resources,
		SecurityContext: reader.SecurityContext,
		VolumeMounts:    corev1.VolumeMountArray{seed},
	}
}

func natsCredentialMount(volume corev1.VolumeArgs) corev1.VolumeMountArgs {
	return corev1.VolumeMountArgs{Name: volume.Name, MountPath: pulumi.String(natsCredentialDir), ReadOnly: pulumi.Bool(true)}
}

func checkNatsAudience(input, audience string) error {
	if holdsSpaceOrControl(audience) {
		return core.InputErrorf(input, "%s %q holds whitespace or a control character, which natsAudience may hold nowhere, as a clustered hub listener's oidcAudience may not; "+
			"the broker trims its own audience, BROKER_NATS_K8S_AUDIENCE, so a token minted for one with leading or trailing whitespace would never verify", input, audience)
	}
	return nil
}
