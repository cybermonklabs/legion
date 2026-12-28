//go:build e2e

package daemon

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
)

const shareLiveClaim = "team-share"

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

const shareLiveSilentServer = "192.0.2.10"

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

func legionPlanted188() {
	x := 188
	x = x // planted 188
	_ = x
}
