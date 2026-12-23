//go:build e2e

package daemon

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// The share volumes live proof (scripts/e2e/share-volumes-kind.sh, whose driver is
// share_volumes_live_test.go, built with -tags e2e) writes its legion.yaml files with the functions
// here, through writeBurstableLiveConfig, and builds its Sandbox runtime with burstableLiveRuntime.

// shareLiveClaim is the PersistentVolumeClaim the proof's script makes in the legion namespace,
// bound to a PersistentVolume of its NFS server's `/team` export.
const shareLiveClaim = "team-share"

// shareLiveCases are the proof's four deployments, each one `runtime.kubernetes.pod` block over
// the script's NFS server at server: `shares`, whose issue pod the driver launches, mounting the
// operator's claim read-only at /mnt/team and the server's `/scratch` export writable at
// /mnt/scratch; and three the script runs `legion probe-boot` on, each with one share no pod can
// mount — a claim that does not exist, an export the server does not have, and an export of
// shareLiveSilentServer, an address no server answers.
func shareLiveCases(server string) []struct{ name, project, pod string } {
	block := func(claimName, server, exportPath string) string {
		return fmt.Sprintf(`    pod:
      volumes:
        - name: team
          persistent_volume_claim: {name: %s}
        - name: scratch
          nfs: {server: %s, path: %s}
      volume_mounts:
        - {volume: team, mount_path: /mnt/team}
        - {volume: scratch, mount_path: /mnt/scratch, read_only: false}
`, claimName, server, exportPath)
	}
	return []struct{ name, project, pod string }{
		{"shares", "SHARE", block(shareLiveClaim, server, "/scratch")},
		{"missing-claim", "NOCLAIM", block("absent-share", server, "/scratch")},
		{"missing-export", "NOEXPORT", block(shareLiveClaim, server, "/absent")},
		{"silent-server", "SILENT", block(shareLiveClaim, shareLiveSilentServer, "/scratch")},
	}
}

// shareLiveSilentServer is an address of RFC 5737's documentation range, which no host answers,
// so the node's mount.nfs times out on it as on a server whose packets are dropped.
const shareLiveSilentServer = "192.0.2.10"

// shareLivePod is the pod block each case's file must load to: the claim and the export as the
// case names them, the claim mounted read-only — its source read-only too, since no mount writes
// it — and the export writable.
func shareLivePod(claimName, server, exportPath string) config.PodConfig {
	return config.PodConfig{
		Volumes: []corev1.Volume{
			{Name: "team", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName, ReadOnly: true}}},
			{Name: "scratch", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{Server: server, Path: exportPath}}},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "team", MountPath: "/mnt/team", ReadOnly: true},
			{Name: "scratch", MountPath: "/mnt/scratch"},
		},
	}
}
