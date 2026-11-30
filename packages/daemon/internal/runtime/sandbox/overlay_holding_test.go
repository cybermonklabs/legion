package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The reasons a role started in a kept pod is not told an overlay entry, as told words them.
const (
	addedSinceReason = "no mount of the pod holds it, while the configuration mounts it"
	unseenReason     = "the daemon cannot see it and the pod's record does not hold it"
)

// noItemReason is the reason an entry the held test answers absent is left out: the volume of the
// kept pod that holds the path projects nothing there.
func noItemReason(volume string) string { return "volume " + volume + " projects no item at it" }

// heldCase is one entry a kept pod's template is asked about: the answer the held test gives it
// (overlayHolding), and what told then decides with a record of the pod holding the entry
// (recorded) and without one (unrecorded), each "" where the entry is told and the reason it is
// left out otherwise.
type heldCase struct {
	file                 string
	want                 overlayAnswer
	recorded, unrecorded string
}

// heldAt is an entry the kept pod surely holds under its volume: told with a record or without.
func heldAt(file, volume string) heldCase {
	return heldCase{file: file, want: overlayAnswer{hold: overlayHeld, volume: volume}}
}

// absentAt is an entry the kept pod's volume surely does not hold: left out with a record or without.
func absentAt(file, volume string) heldCase {
	return heldCase{file, overlayAnswer{hold: overlayAbsent, volume: volume}, noItemReason(volume), noItemReason(volume)}
}

// unseenAt is an entry under a mount of the kept pod whose template cannot say whether the file is
// there: told only where the pod's record holds it.
func unseenAt(file, volume string) heldCase {
	return heldCase{file, overlayAnswer{hold: overlayUnseen, volume: volume}, "", unseenReason}
}

// keptIssuePod is a kept issue pod's template: its one container, named as an issue role's
// (podContainer), mounting mounts, over volumes.
func keptIssuePod(mounts []corev1.VolumeMount, volumes ...corev1.Volume) corev1.PodSpec {
	return corev1.PodSpec{
		Containers: []corev1.Container{{Name: podContainer(claim.RoleTester), VolumeMounts: mounts}},
		Volumes:    volumes,
	}
}

// checkHeld asks r's held test about c.file in pod, read as a role reads it (roleMounts), and
// checks both the answer and what a role is told of the entry with a record and without.
func checkHeld(t *testing.T, row string, r *Runtime, pod corev1.PodSpec, c heldCase) {
	t.Helper()
	seen, ok := roleMounts(pod, claim.RoleTester)
	if !ok {
		t.Fatalf("%s: the kept template holds no %s container", row, podContainer(claim.RoleTester))
	}
	got := r.overlayHolding(seen, pod.Volumes, c.file)
	if got != c.want {
		t.Errorf("%s: %s answered %s, want %s", row, c.file, describeAnswer(got), describeAnswer(c.want))
	}
	checkTold(t, row, c.file, got, c.recorded, c.unrecorded)
}

// checkTold checks what a role is told of the entry file the held test answered answer for, with a
// record of the pod holding it (recorded) and without one (unrecorded), "" meaning told.
func checkTold(t *testing.T, row, file string, answer overlayAnswer, recorded, unrecorded string) {
	t.Helper()
	for _, c := range []struct {
		inRecord bool
		want     string
	}{{true, recorded}, {false, unrecorded}} {
		if told, why := answer.told(c.inRecord); told != (c.want == "") || why != c.want {
			t.Errorf("%s: %s answered %s, with the record holding it %v: %s, want %s",
				row, file, describeAnswer(answer), c.inRecord, toldName(told, why), toldName(c.want == "", c.want))
		}
	}
}

// toldName names what told decided: "told", or "left out" with its reason.
func toldName(told bool, why string) string {
	if told && why == "" {
		return "told"
	}
	if told {
		return "told, with the reason " + why
	}
	return "left out, " + why
}

// describeAnswer names every field of the held test's answer.
func describeAnswer(a overlayAnswer) string {
	hold := map[overlayHold]string{overlayHeld: "held", overlayAbsent: "absent", overlayUnseen: "unseen"}[a.hold]
	if hold == "" {
		hold = fmt.Sprintf("hold %d", a.hold)
	}
	return fmt.Sprintf("%s (volume %q, no mount of the pod %v, no mount of the configuration %v)", hold, a.volume, a.noPodMount, a.noConfiguredMount)
}

func item(key, path string) corev1.KeyToPath { return corev1.KeyToPath{Key: key, Path: path} }

func configMapVolume(name, object string, optional bool, items ...corev1.KeyToPath) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: object}, Items: items, Optional: new(optional),
	}}}
}

func secretVolume(name, object string, optional bool, items ...corev1.KeyToPath) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
		SecretName: object, Items: items, Optional: new(optional),
	}}}
}

func projectedVolume(name string, sources ...corev1.VolumeProjection) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: sources}}}
}

func hostPathVolume(name string, kind *corev1.HostPathType) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/srv/acme", Type: kind}}}
}

func configMapSource(object string, optional bool, items ...corev1.KeyToPath) corev1.VolumeProjection {
	return corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{
		LocalObjectReference: corev1.LocalObjectReference{Name: object}, Items: items, Optional: new(optional),
	}}
}

func secretSource(object string, optional bool, items ...corev1.KeyToPath) corev1.VolumeProjection {
	return corev1.VolumeProjection{Secret: &corev1.SecretProjection{
		LocalObjectReference: corev1.LocalObjectReference{Name: object}, Items: items, Optional: new(optional),
	}}
}

func tokenSource(path string) corev1.VolumeProjection {
	return corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "acme", Path: path}}
}

func downwardItems(paths ...string) []corev1.DownwardAPIVolumeFile {
	var files []corev1.DownwardAPIVolumeFile
	for _, p := range paths {
		files = append(files, corev1.DownwardAPIVolumeFile{Path: p, FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels"}})
	}
	return files
}

func dirMount(volume, at string) corev1.VolumeMount {
	return corev1.VolumeMount{Name: volume, MountPath: at, ReadOnly: true}
}

func fileMount(volume, at, subPath string) corev1.VolumeMount {
	return corev1.VolumeMount{Name: volume, MountPath: at, SubPath: subPath, ReadOnly: true}
}

// acmeConfiguration is the operator's runtime.kubernetes.pod the rows are read under: a ConfigMap
// directory at /etc/acme, which mounts every entry of the rows but the image's file, and the
// overlays directory at /etc/acme/overlays, whose configured items list new.yml, which no kept
// template of the rows lists.
func acmeConfiguration() Pod {
	return Pod{
		Volumes: []corev1.Volume{
			configMapVolume("acme-config", "acme-1", false),
			configMapVolume("overlays", "acme-2", false, item("tester.yml", "tester.yml"), item("new.yml", "new.yml")),
		},
		VolumeMounts: []corev1.VolumeMount{dirMount("acme-config", "/etc/acme"), dirMount("overlays", "/etc/acme/overlays")},
	}
}

// A kept pod's held test reads the pod's own stored template, and nothing else, to say whether the
// pod holds a file at an overlay entry: the deepest mount at or above the entry, as the kernel
// resolves the path, decides, and the volume that mount names answers by its kind, its items, its
// optional flag and the shape of the mount (each row is the approved table's key). The
// configuration is read only to tell a file of the image from an entry mounted since the pod was
// made; no configured volume, item or subPath, and no object the API server holds, moves an
// answer. Each row checks the answer and what a role started in the pod is told of the entry, with
// a record of the pod holding it and without one.
func TestAKeptPodsHeldTestReadsItsOwnTemplate(t *testing.T) {
	t.Parallel()
	r := runtimeWithOptions(t, func(o *Options) { o.Pod = acmeConfiguration() })
	elsewhere := []corev1.VolumeMount{dirMount("elsewhere", "/var/run/acme")}
	scratch := corev1.Volume{Name: "elsewhere", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	kind := func(k corev1.HostPathType) *corev1.HostPathType { return &k }
	for _, tc := range []struct {
		name    string
		mounts  []corev1.VolumeMount
		volumes []corev1.Volume
		cases   []heldCase
	}{
		{"k1-image-file", elsewhere, []corev1.Volume{scratch}, []heldCase{
			{"/usr/share/acme/overlay.yml", overlayAnswer{hold: overlayUnseen, noPodMount: true, noConfiguredMount: true}, "", ""},
		}},
		{"k2-mount-added-since", elsewhere, []corev1.Volume{scratch}, []heldCase{
			{"/etc/acme/added.yml", overlayAnswer{hold: overlayUnseen, noPodMount: true}, "", addedSinceReason},
		}},
		{"k3-subpath-item", []corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/role.yml", "role.yml"),
			fileMount("secret-overlays", "/etc/acme/secret.yml", "nested/secret.yml"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false, item("role-overlay", "role.yml")),
			secretVolume("secret-overlays", "acme-3", false, item("secret-overlay", "nested/secret.yml")),
		}, []heldCase{heldAt("/etc/acme/role.yml", "overlays"), heldAt("/etc/acme/secret.yml", "secret-overlays")}},
		{"k4-subpath-no-item", []corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/other.yml", "other.yml"),
			fileMount("overlays", "/etc/acme/roles.yml", "roles"),
			fileMount("secret-overlays", "/etc/acme/secret.yml", "other.yml"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false, item("role", "role.yml"), item("tester", "roles/tester.yml")),
			secretVolume("secret-overlays", "acme-3", false, item("secret", "secret.yml")),
		}, []heldCase{
			absentAt("/etc/acme/other.yml", "overlays"),
			absentAt("/etc/acme/roles.yml", "overlays"),
			absentAt("/etc/acme/secret.yml", "secret-overlays"),
		}},
		{"k5-directory-item", []corev1.VolumeMount{
			dirMount("overlays", "/etc/acme/overlays"),
			dirMount("secret-overlays", "/etc/acme/secrets"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-2", false, item("tester", "roles/tester.yml")),
			secretVolume("secret-overlays", "acme-3", false, item("secret", "secret.yml")),
		}, []heldCase{
			heldAt("/etc/acme/overlays/roles/tester.yml", "overlays"),
			heldAt("/etc/acme/secrets/secret.yml", "secret-overlays"),
			absentAt("/etc/acme/overlays/roles", "overlays"),
			absentAt("/etc/acme/secrets/other.yml", "secret-overlays"),
		}},
		// The configured overlays volume lists new.yml (acmeConfiguration); the kept template's
		// does not, and the template is what the pod holds.
		{"k5-directory-no-item", []corev1.VolumeMount{dirMount("overlays", "/etc/acme/overlays")}, []corev1.Volume{
			configMapVolume("overlays", "acme-2", false, item("tester.yml", "tester.yml")),
		}, []heldCase{absentAt("/etc/acme/overlays/new.yml", "overlays")}},
		{"k6-optional-listed", []corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/role.yml", "role.yml"),
			dirMount("secret-overlays", "/etc/acme/secrets"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", true, item("role", "role.yml")),
			secretVolume("secret-overlays", "acme-3", true, item("secret", "secret.yml")),
		}, []heldCase{unseenAt("/etc/acme/role.yml", "overlays"), unseenAt("/etc/acme/secrets/secret.yml", "secret-overlays")}},
		{"k6-optional-unlisted", []corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/role.yml", "other.yml"),
			dirMount("secret-overlays", "/etc/acme/secrets"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", true, item("role", "role.yml")),
			secretVolume("secret-overlays", "acme-3", true, item("secret", "secret.yml")),
		}, []heldCase{absentAt("/etc/acme/role.yml", "overlays"), absentAt("/etc/acme/secrets/other.yml", "secret-overlays")}},
		{"k7-configmap-no-items", []corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/role.yml", "role.yml"),
			dirMount("overlays", "/etc/acme/overlays"),
			fileMount("optional-overlays", "/etc/acme/optional.yml", "optional.yml"),
			dirMount("optional-overlays", "/etc/acme/optional"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false),
			configMapVolume("optional-overlays", "acme-2", true),
		}, []heldCase{
			unseenAt("/etc/acme/role.yml", "overlays"),
			unseenAt("/etc/acme/overlays/tester.yml", "overlays"),
			unseenAt("/etc/acme/optional.yml", "optional-overlays"),
			unseenAt("/etc/acme/optional/tester.yml", "optional-overlays"),
		}},
		{"k7-secret-no-items", []corev1.VolumeMount{
			fileMount("secrets", "/etc/acme/role.yml", "role.yml"),
			dirMount("secrets", "/etc/acme/secrets"),
			fileMount("optional-secrets", "/etc/acme/optional.yml", "optional.yml"),
			dirMount("optional-secrets", "/etc/acme/optional"),
		}, []corev1.Volume{
			secretVolume("secrets", "acme-1", false),
			secretVolume("optional-secrets", "acme-2", true),
		}, []heldCase{
			unseenAt("/etc/acme/role.yml", "secrets"),
			unseenAt("/etc/acme/secrets/tester.yml", "secrets"),
			unseenAt("/etc/acme/optional.yml", "optional-secrets"),
			unseenAt("/etc/acme/optional/tester.yml", "optional-secrets"),
		}},
		{"k8-projected-token", []corev1.VolumeMount{dirMount("token", "/etc/acme/token")}, []corev1.Volume{
			projectedVolume("token", tokenSource("token")),
		}, []heldCase{heldAt("/etc/acme/token/token", "token")}},
		{"k8-projected-item", []corev1.VolumeMount{dirMount("projected", "/etc/acme/projected")}, []corev1.Volume{
			projectedVolume("projected",
				configMapSource("acme-1", true, item("both", "both.yml")),
				configMapSource("acme-2", false, item("role", "role.yml"), item("both", "both.yml")),
				secretSource("acme-3", false, item("secret", "nested/secret.yml")),
				corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{Items: downwardItems("labels")}},
				corev1.VolumeProjection{ClusterTrustBundle: &corev1.ClusterTrustBundleProjection{Name: new("acme"), Path: "bundle.pem"}},
			),
		}, []heldCase{
			heldAt("/etc/acme/projected/role.yml", "projected"),
			heldAt("/etc/acme/projected/both.yml", "projected"),
			heldAt("/etc/acme/projected/nested/secret.yml", "projected"),
			heldAt("/etc/acme/projected/labels", "projected"),
			heldAt("/etc/acme/projected/bundle.pem", "projected"),
		}},
		{"k8-projected-optional", []corev1.VolumeMount{dirMount("projected", "/etc/acme/projected")}, []corev1.Volume{
			projectedVolume("projected",
				configMapSource("acme-1", true, item("role", "role.yml")),
				secretSource("acme-3", true, item("secret", "secret.yml")),
				configMapSource("acme-2", false, item("other", "other.yml")),
			),
		}, []heldCase{unseenAt("/etc/acme/projected/role.yml", "projected"), unseenAt("/etc/acme/projected/secret.yml", "projected")}},
		{"k8-projected-no-items", []corev1.VolumeMount{
			dirMount("projected", "/etc/acme/projected"),
			dirMount("secret-projected", "/etc/acme/secret-projected"),
		}, []corev1.Volume{
			projectedVolume("projected", configMapSource("acme-1", false), tokenSource("token")),
			projectedVolume("secret-projected", secretSource("acme-3", false), tokenSource("token")),
		}, []heldCase{unseenAt("/etc/acme/projected/role.yml", "projected"), unseenAt("/etc/acme/secret-projected/role.yml", "secret-projected")}},
		{"k8-projected-none", []corev1.VolumeMount{
			dirMount("projected", "/etc/acme/projected"),
			dirMount("empty", "/etc/acme/empty"),
		}, []corev1.Volume{
			projectedVolume("projected",
				configMapSource("acme-1", false, item("other", "other.yml")),
				tokenSource("token"),
				corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{Items: downwardItems("labels")}},
				corev1.VolumeProjection{ClusterTrustBundle: &corev1.ClusterTrustBundleProjection{Name: new("acme"), Path: "bundle.pem"}},
			),
			projectedVolume("empty"),
		}, []heldCase{absentAt("/etc/acme/projected/role.yml", "projected"), absentAt("/etc/acme/empty/role.yml", "empty")}},
		{"k9-claim", []corev1.VolumeMount{
			dirMount("share", "/etc/acme/share"),
			fileMount("share", "/etc/acme/role.yml", "roles/role.yml"),
		}, []corev1.Volume{{Name: "share", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "acme"},
		}}}, []heldCase{unseenAt("/etc/acme/share/role.yml", "share"), unseenAt("/etc/acme/role.yml", "share")}},
		{"k9-nfs", []corev1.VolumeMount{
			dirMount("export", "/etc/acme/export"),
			fileMount("export", "/etc/acme/role.yml", "roles/role.yml"),
		}, []corev1.Volume{{Name: "export", VolumeSource: corev1.VolumeSource{
			NFS: &corev1.NFSVolumeSource{Server: "nas.example", Path: "/exports/acme"},
		}}}, []heldCase{unseenAt("/etc/acme/export/role.yml", "export"), unseenAt("/etc/acme/role.yml", "export")}},
		{"k10-empty-dir", []corev1.VolumeMount{dirMount("scratch", "/etc/acme/scratch")}, []corev1.Volume{
			{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
		}, []heldCase{unseenAt("/etc/acme/scratch/role.yml", "scratch")}},
		{"k10-issue-disk", []corev1.VolumeMount{dirMount("issue", "/etc/acme/issue")}, []corev1.Volume{
			{Name: "issue", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}},
		}, []heldCase{unseenAt("/etc/acme/issue/role.yml", "issue")}},
		{"k10-downward-api", []corev1.VolumeMount{dirMount("pod", "/etc/acme/pod")}, []corev1.Volume{
			{Name: "pod", VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{Items: downwardItems("labels")}}},
		}, []heldCase{heldAt("/etc/acme/pod/labels", "pod"), unseenAt("/etc/acme/pod/role.yml", "pod")}},
		{"k10-hostpath-directory", []corev1.VolumeMount{
			dirMount("directory", "/etc/acme/directory"),
			dirMount("directory-or-create", "/etc/acme/directory-or-create"),
			dirMount("unset", "/etc/acme/unset"),
			dirMount("empty-type", "/etc/acme/empty-type"),
			dirMount("socket", "/etc/acme/socket"),
			dirMount("char-device", "/etc/acme/char-device"),
			dirMount("block-device", "/etc/acme/block-device"),
		}, []corev1.Volume{
			hostPathVolume("directory", kind(corev1.HostPathDirectory)),
			hostPathVolume("directory-or-create", kind(corev1.HostPathDirectoryOrCreate)),
			hostPathVolume("unset", nil),
			hostPathVolume("empty-type", kind(corev1.HostPathUnset)),
			hostPathVolume("socket", kind(corev1.HostPathSocket)),
			hostPathVolume("char-device", kind(corev1.HostPathCharDev)),
			hostPathVolume("block-device", kind(corev1.HostPathBlockDev)),
		}, []heldCase{
			unseenAt("/etc/acme/directory/role.yml", "directory"),
			unseenAt("/etc/acme/directory-or-create/role.yml", "directory-or-create"),
			unseenAt("/etc/acme/unset/role.yml", "unset"),
			unseenAt("/etc/acme/empty-type/role.yml", "empty-type"),
			unseenAt("/etc/acme/socket/role.yml", "socket"),
			unseenAt("/etc/acme/char-device/role.yml", "char-device"),
			unseenAt("/etc/acme/block-device/role.yml", "block-device"),
		}},
		{"k11-volume-at-path", []corev1.VolumeMount{
			dirMount("overlays", "/etc/acme/role.yml"),
			dirMount("secrets", "/etc/acme/secret.yml"),
			dirMount("scratch", "/etc/acme/scratch.yml"),
			dirMount("share", "/etc/acme/share.yml"),
			dirMount("token", "/etc/acme/token.yml"),
			dirMount("pod", "/etc/acme/pod.yml"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false, item("role", "role.yml")),
			secretVolume("secrets", "acme-3", false, item("secret", "secret.yml")),
			{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "acme"}}},
			projectedVolume("token", tokenSource("token")),
			{Name: "pod", VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{Items: downwardItems("labels")}}},
		}, []heldCase{
			absentAt("/etc/acme/role.yml", "overlays"),
			absentAt("/etc/acme/secret.yml", "secrets"),
			absentAt("/etc/acme/scratch.yml", "scratch"),
			absentAt("/etc/acme/share.yml", "share"),
			absentAt("/etc/acme/token.yml", "token"),
			absentAt("/etc/acme/pod.yml", "pod"),
		}},
		{"k11-hostpath-file", []corev1.VolumeMount{dirMount("file", "/etc/acme/role.yml")}, []corev1.Volume{
			hostPathVolume("file", kind(corev1.HostPathFile)),
		}, []heldCase{heldAt("/etc/acme/role.yml", "file")}},
		{"k11-hostpath-file-or-create", []corev1.VolumeMount{dirMount("file-or-create", "/etc/acme/role.yml")}, []corev1.Volume{
			hostPathVolume("file-or-create", kind(corev1.HostPathFileOrCreate)),
		}, []heldCase{heldAt("/etc/acme/role.yml", "file-or-create")}},
		{"k11-hostpath-unset", []corev1.VolumeMount{
			dirMount("unset", "/etc/acme/role.yml"),
			dirMount("empty-type", "/etc/acme/other.yml"),
		}, []corev1.Volume{
			hostPathVolume("unset", nil),
			hostPathVolume("empty-type", kind(corev1.HostPathUnset)),
		}, []heldCase{unseenAt("/etc/acme/role.yml", "unset"), unseenAt("/etc/acme/other.yml", "empty-type")}},
		{"k11-hostpath-directory", []corev1.VolumeMount{
			dirMount("directory", "/etc/acme/directory.yml"),
			dirMount("directory-or-create", "/etc/acme/directory-or-create.yml"),
			dirMount("socket", "/etc/acme/socket.yml"),
			dirMount("char-device", "/etc/acme/char-device.yml"),
			dirMount("block-device", "/etc/acme/block-device.yml"),
		}, []corev1.Volume{
			hostPathVolume("directory", kind(corev1.HostPathDirectory)),
			hostPathVolume("directory-or-create", kind(corev1.HostPathDirectoryOrCreate)),
			hostPathVolume("socket", kind(corev1.HostPathSocket)),
			hostPathVolume("char-device", kind(corev1.HostPathCharDev)),
			hostPathVolume("block-device", kind(corev1.HostPathBlockDev)),
		}, []heldCase{
			absentAt("/etc/acme/directory.yml", "directory"),
			absentAt("/etc/acme/directory-or-create.yml", "directory-or-create"),
			absentAt("/etc/acme/socket.yml", "socket"),
			absentAt("/etc/acme/char-device.yml", "char-device"),
			absentAt("/etc/acme/block-device.yml", "block-device"),
		}},
		{"k11-below-hostpath-file", []corev1.VolumeMount{
			dirMount("file", "/etc/acme/file"),
			dirMount("file-or-create", "/etc/acme/file-or-create"),
			fileMount("file", "/etc/acme/role.yml", "role.yml"),
		}, []corev1.Volume{
			hostPathVolume("file", kind(corev1.HostPathFile)),
			hostPathVolume("file-or-create", kind(corev1.HostPathFileOrCreate)),
		}, []heldCase{
			absentAt("/etc/acme/file/role.yml", "file"),
			absentAt("/etc/acme/file-or-create/role.yml", "file-or-create"),
			absentAt("/etc/acme/role.yml", "file"),
		}},
		{"k12-undeclared-volume", []corev1.VolumeMount{
			fileMount("missing", "/etc/acme/role.yml", "role.yml"),
			dirMount("missing", "/etc/acme/missing"),
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false, item("role", "role.yml")),
		}, []heldCase{unseenAt("/etc/acme/role.yml", "missing"), unseenAt("/etc/acme/missing/role.yml", "missing")}},
		{"k12-subpath-expr", []corev1.VolumeMount{
			{Name: "overlays", MountPath: "/etc/acme/role.yml", SubPathExpr: "$(POD_NAME)", ReadOnly: true},
		}, []corev1.Volume{
			configMapVolume("overlays", "acme-1", false, item("role", "role.yml")),
		}, []heldCase{unseenAt("/etc/acme/role.yml", "overlays")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := keptIssuePod(tc.mounts, tc.volumes...)
			for _, c := range tc.cases {
				checkHeld(t, tc.name, r, pod, c)
			}
		})
	}

	// An optional ConfigMap's key may be missing from the object, and the held test reads no
	// object: the answer is the same unseen whether the ConfigMap holds the key or not, and the
	// runtime asks the API server for no ConfigMap to give it.
	optionalKey := func(t *testing.T, row string, data map[string]string) {
		object := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "acme-1", Namespace: testNamespace}, Data: data}
		g := newRig(t, []k8sruntime.Object{object}, withOptions(func(o *Options) { o.Pod = acmeConfiguration() }))
		g.clearActions()
		pod := keptIssuePod([]corev1.VolumeMount{fileMount("overlays", "/etc/acme/role.yml", "role.yml")},
			configMapVolume("overlays", "acme-1", true, item("role.yml", "role.yml")))
		checkHeld(t, row, g.r, pod, unseenAt("/etc/acme/role.yml", "overlays"))
		for _, a := range g.requests() {
			if a.resource == "configmaps" {
				t.Errorf("%s: the held test made the request %s %s %s, want no read of any ConfigMap", row, a.verb, a.resource, a.name)
			}
		}
	}
	t.Run("k6-optional-key-present", func(t *testing.T) {
		optionalKey(t, "k6-optional-key-present", map[string]string{"role.yml": "acme: true\n"})
	})
	t.Run("k6-optional-key-absent", func(t *testing.T) {
		optionalKey(t, "k6-optional-key-absent", map[string]string{"other.yml": "acme: true\n"})
	})

	// Every kind of volume a Kubernetes library declares answers by the table under a directory
	// mount above the entry, built with nothing set but its kind. A kind the map lacks — one a
	// later library adds — fails here by name, so the table is read for it before it reaches a
	// kept pod, and the code answers such a kind unseen meanwhile, as it answers a volume of no
	// kind at all.
	t.Run("every-volume-source", func(t *testing.T) {
		want := map[string]overlayHold{
			"HostPath":              overlayUnseen, // K10: a hostPath of no type set
			"EmptyDir":              overlayUnseen, // K10
			"GCEPersistentDisk":     overlayUnseen, // K10
			"AWSElasticBlockStore":  overlayUnseen, // K10
			"GitRepo":               overlayUnseen, // K10
			"Secret":                overlayUnseen, // K7: no items
			"NFS":                   overlayUnseen, // K9
			"ISCSI":                 overlayUnseen, // K10
			"Glusterfs":             overlayUnseen, // K10
			"PersistentVolumeClaim": overlayUnseen, // K9
			"RBD":                   overlayUnseen, // K10
			"FlexVolume":            overlayUnseen, // K10
			"Cinder":                overlayUnseen, // K10
			"CephFS":                overlayUnseen, // K10
			"Flocker":               overlayUnseen, // K10
			"DownwardAPI":           overlayUnseen, // K10: no item at the path
			"FC":                    overlayUnseen, // K10
			"AzureFile":             overlayUnseen, // K10
			"ConfigMap":             overlayUnseen, // K7: no items
			"VsphereVolume":         overlayUnseen, // K10
			"Quobyte":               overlayUnseen, // K10
			"AzureDisk":             overlayUnseen, // K10
			"PhotonPersistentDisk":  overlayUnseen, // K10
			"Projected":             overlayAbsent, // K8: no source writes the path
			"PortworxVolume":        overlayUnseen, // K10
			"ScaleIO":               overlayUnseen, // K10
			"StorageOS":             overlayUnseen, // K10
			"CSI":                   overlayUnseen, // K10
			"Ephemeral":             overlayUnseen, // K10
			"Image":                 overlayUnseen, // K10
		}
		const file = "/etc/acme/volume/role.yml"
		mounts := []corev1.VolumeMount{dirMount("volume", "/etc/acme/volume")}
		sources := reflect.TypeFor[corev1.VolumeSource]()
		declared := map[string]bool{}
		for field := range sources.Fields() {
			declared[field.Name] = true
			hold, ok := want[field.Name]
			if !ok {
				t.Errorf("every-volume-source: corev1.VolumeSource declares %s, which this row has no answer for: read the table for it and add it", field.Name)
				continue
			}
			var source corev1.VolumeSource
			reflect.ValueOf(&source).Elem().FieldByIndex(field.Index).Set(reflect.New(field.Type.Elem()))
			c := unseenAt(file, "volume")
			if hold == overlayAbsent {
				c = absentAt(file, "volume")
			}
			checkHeld(t, "every-volume-source "+field.Name, r, keptIssuePod(mounts, corev1.Volume{Name: "volume", VolumeSource: source}), c)
		}
		for name := range want {
			if !declared[name] {
				t.Errorf("every-volume-source: the row answers %s, which corev1.VolumeSource no longer declares", name)
			}
		}
		checkHeld(t, "every-volume-source of no kind", r, keptIssuePod(mounts, corev1.Volume{Name: "volume"}), unseenAt(file, "volume"))
	})

	// The configured volume of the same name may list other items, fill from another ConfigMap and
	// mount by another subPath; the kept pod holds what its template mounts, so the answer stays
	// held.
	t.Run("changed-configuration", func(t *testing.T) {
		changed := runtimeWithOptions(t, func(o *Options) {
			o.Pod = Pod{
				Volumes: []corev1.Volume{
					configMapVolume("overlays", "acme-2", false, item("other", "other.yml")),
					configMapVolume("directory", "acme-4", false, item("elsewhere", "elsewhere.yml")),
				},
				VolumeMounts: []corev1.VolumeMount{
					fileMount("overlays", "/etc/acme/role.yml", "other.yml"),
					fileMount("directory", "/etc/acme/directory/roles/role.yml", "elsewhere.yml"),
				},
			}
		})
		pod := keptIssuePod([]corev1.VolumeMount{
			fileMount("overlays", "/etc/acme/role.yml", "role.yml"),
			dirMount("directory", "/etc/acme/directory"),
		},
			configMapVolume("overlays", "acme-1", false, item("role", "role.yml")),
			configMapVolume("directory", "acme-3", false, item("role", "roles/role.yml")),
		)
		checkHeld(t, "changed-configuration k3", changed, pod, heldAt("/etc/acme/role.yml", "overlays"))
		checkHeld(t, "changed-configuration k5", changed, pod, heldAt("/etc/acme/directory/roles/role.yml", "directory"))
	})

	// The deepest mount at or above the entry decides, in whichever order the container lists its
	// mounts; a mount below the entry, or one whose path only begins with the entry's, does not
	// count; and a mount under HomeMountsDir is read at the home path a role sees it at.
	t.Run("deepest-mount", func(t *testing.T) {
		outer := dirMount("outer", "/etc/acme/outer")
		inner := fileMount("inner", "/etc/acme/outer/role.yml", "role.yml")
		hiding := fileMount("inner", "/etc/acme/outer/hidden.yml", "hidden.yml")
		volumes := []corev1.Volume{
			configMapVolume("outer", "acme-1", false, item("hidden", "hidden.yml"), item("listed", "listed.yml")),
			configMapVolume("inner", "acme-2", false, item("role", "role.yml")),
			{Name: "below", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		}
		below := []corev1.VolumeMount{dirMount("below", "/etc/acme/outer/listed.yml/below"), dirMount("below", "/etc/acme/outer/listed.yml.d")}
		for _, mounts := range [][]corev1.VolumeMount{
			append([]corev1.VolumeMount{outer, inner, hiding}, below...),
			append([]corev1.VolumeMount{inner, hiding, outer}, below...),
		} {
			pod := keptIssuePod(mounts, volumes...)
			checkHeld(t, "deepest-mount", r, pod, heldAt("/etc/acme/outer/role.yml", "inner"))
			checkHeld(t, "deepest-mount", r, pod, absentAt("/etc/acme/outer/hidden.yml", "inner"))
			checkHeld(t, "deepest-mount", r, pod, heldAt("/etc/acme/outer/listed.yml", "outer"))
		}
		home := keptIssuePod([]corev1.VolumeMount{fileMount("operator-config", HomeMountsDir+strings.TrimPrefix(ompAgentDir, podHome)+"/models.yml", "models.yml")},
			configMapVolume("operator-config", "acme-1", false, item("models.yml", "models.yml")))
		checkHeld(t, "deepest-mount under HomeMountsDir", r, home, heldAt(ompAgentDir+"/models.yml", "operator-config"))
	})

	// A kept issue pod's template as a deployment stored it, its names made neutral: every
	// overlay it mounts by subPath under /etc/legion-operator is held, and so are the two the
	// home holds in the role's view and the transcript store's token. An overlay the
	// configuration mounts since, which the template does not, is an entry mounted since the pod
	// was made, told only from a record.
	t.Run("captured-infra-template", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "kept-template.json"))
		if err != nil {
			t.Fatal(err)
		}
		var kept struct {
			VolumeMounts []corev1.VolumeMount `json:"volumeMounts"`
			Volumes      []corev1.Volume      `json:"volumes"`
		}
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
		const project = "/etc/legion-operator/project.yml"
		configured := runtimeWithOptions(t, func(o *Options) {
			o.Pod.Volumes = append(o.Pod.Volumes, configMapVolume("acme-project", "acme", false, item("project.yml", "project.yml")))
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, fileMount("acme-project", project, "project.yml"))
		})
		pod := keptIssuePod(kept.VolumeMounts, kept.Volumes...)
		var overlays []heldCase
		for _, m := range kept.VolumeMounts {
			if m.SubPath != "" && strings.HasPrefix(m.MountPath, "/etc/legion-operator/") {
				overlays = append(overlays, heldAt(m.MountPath, m.Name))
			}
		}
		if len(overlays) != 12 {
			t.Errorf("captured-infra-template: the template mounts %d overlays by subPath under /etc/legion-operator, want the capture's 12", len(overlays))
		}
		for _, c := range append(overlays,
			heldAt(ompAgentDir+"/models.yml", "operator-route"),
			heldAt(ompAgentDir+"/lsp.yml", "operator-lsp"),
			heldAt("/var/run/secrets/transcript-store/token", "transcript-store-token"),
			heldCase{project, overlayAnswer{hold: overlayUnseen, noPodMount: true}, "", addedSinceReason},
		) {
			checkHeld(t, "captured-infra-template", configured, pod, c)
		}
	})

	// told's table over every answer the held test gives, with a record of the pod holding the
	// entry and without one.
	t.Run("told-rule", func(t *testing.T) {
		for _, tc := range []struct {
			name                 string
			answer               overlayAnswer
			recorded, unrecorded string
		}{
			{"held", overlayAnswer{hold: overlayHeld, volume: "overlays"}, "", ""},
			{"absent", overlayAnswer{hold: overlayAbsent, volume: "overlays"}, noItemReason("overlays"), noItemReason("overlays")},
			{"unseen, a file of the image", overlayAnswer{hold: overlayUnseen, noPodMount: true, noConfiguredMount: true}, "", ""},
			{"unseen, mounted since the pod was made", overlayAnswer{hold: overlayUnseen, noPodMount: true}, "", addedSinceReason},
			{"unseen under a mount of the pod", overlayAnswer{hold: overlayUnseen, volume: "share"}, "", unseenReason},
		} {
			checkTold(t, "told-rule "+tc.name, "the entry", tc.answer, tc.recorded, tc.unrecorded)
		}
	})

	// An arm's file under a ConfigMap volume that lists no items is one the template cannot show.
	// A launch that keeps the pod tells it where the pod's record lists it among the arms' files,
	// the files the pod was made to hold, and carries the arm; it leaves the file out of a pod
	// with no record, naming the key the operator wrote it under, and carries no arm.
	t.Run("arm-file-no-items", func(t *testing.T) {
		const (
			armFile = "/etc/acme/arm.yml"
			field   = "projects.ACME.experiments.acme.variants.on.config_files"
		)
		declared := runtimeWithOptions(t, func(o *Options) {
			o.Pod = acmeConfiguration()
			o.ExperimentVariants = []runtime.Variant{
				{Experiment: "acme", Name: "on", ConfigFiles: []string{armFile}, ConfigFilesField: field},
				{Experiment: "acme", Name: "off"},
			}
		})
		spec := workerSpec(t)
		spec.Variants = []runtime.Variant{{Experiment: "acme", Name: "on", ConfigFiles: []string{armFile}, ConfigFilesField: field}}
		l := launchOf(t, declared, spec)
		template := declared.podTemplate(l)
		checkHeld(t, "arm-file-no-items", declared, template.Spec, unseenAt(armFile, "acme-config"))
		kept := func(t *testing.T) keptPod {
			t.Helper()
			kept, readable := declared.keptBy(&sandbox{Spec: sandboxSpec{PodTemplate: template}}, "", l)
			if !readable {
				t.Fatal("arm-file-no-items: keptBy could not read the pod's template")
			}
			return kept
		}
		recorded := kept(t)
		if !slices.Contains(recorded.told, armFile) {
			t.Errorf("arm-file-no-items: a kept pod whose record lists the arm's file tells %q, want %s among it", recorded.told, armFile)
		}
		if !reflect.DeepEqual(recorded.carried, spec.Variants) || len(recorded.leftOut) > 0 || len(recorded.notCarried) > 0 {
			t.Errorf("arm-file-no-items: a kept pod whose record lists the arm's file carries %+v, leaves out %q and does not carry %q, want the arm carried and nothing left out",
				recorded.carried, recorded.leftOut, recorded.notCarried)
		}
		delete(template.Metadata.Annotations, settingsOverlaysAnnotation)
		unrecorded := kept(t)
		if slices.Contains(unrecorded.told, armFile) {
			t.Errorf("arm-file-no-items: a kept pod with no record tells %q, want no %s: nothing shows that the pod holds it", unrecorded.told, armFile)
		}
		if want := []string{field + " " + armFile + ": " + unseenReason}; !slices.Equal(unrecorded.leftOut, want) {
			t.Errorf("arm-file-no-items: a kept pod with no record leaves out %q, want exactly %q", unrecorded.leftOut, want)
		}
		if want := []string{"acme/on"}; len(unrecorded.carried) > 0 || !slices.Equal(unrecorded.notCarried, want) {
			t.Errorf("arm-file-no-items: a kept pod with no record carries %+v and does not carry %q, want none carried and %q not carried",
				unrecorded.carried, unrecorded.notCarried, want)
		}
	})
}
