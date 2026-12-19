package configdigest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// blockHeader is a legion.yaml with a runtime.kubernetes block the daemon's reader takes and no
// pod block: a caller appends `    pod:` and its members.
const blockHeader = `project: ACME
state_dir: /legion/state
dispatch_token_file: /etc/legion/dispatch-token
runtime:
  kubernetes:
    namespace: legion-acme
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: standard
    session_store: postgres
    session_dsn_secret: SESSION_DSN
`

// loadPod is the kubernetes block of blockHeader with pod, the members of its pod block, as the
// daemon's own reader loads it.
func loadPod(t *testing.T, pod string) *config.Kubernetes {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(blockHeader+"    pod:\n"+pod), 0o600); err != nil {
		t.Fatal(err)
	}
	block, err := config.ReadKubernetesFile(path)
	if err != nil {
		t.Fatalf("the daemon's reader refused the pod block: %v", err)
	}
	return block
}

func configMap(name string, data map[string]string, binary map[string][]byte) corev1.ConfigMap {
	return corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "legion-acme", Name: name},
		Data:       data,
		BinaryData: binary,
	}
}

func file(configMap, key, destination, value string) Record {
	return Record{Input{"legion-acme", configMap, key, KindFile, destination}, []byte(value)}
}

func sameRecords(a, b []Record) bool {
	return slices.EqualFunc(a, b, func(x, y Record) bool { return x.Input == y.Input && bytes.Equal(x.Value, y.Value) })
}

// Each route the canonical records cover, read from a pod block the daemon's reader loaded: a
// sub_path file at mount_path itself, a directory mount's items under mount_path, a whole-map
// mount's every key, a projected volume's ConfigMap sources, binaryData's decoded bytes; and each
// input that contributes nothing.
func TestRecordsFollowEachRouteOfAMountedConfigMap(t *testing.T) {
	t.Parallel()
	blob := string([]byte{0x00, 0x01, 0x02, 0xff})
	for _, tc := range []struct {
		name    string
		pod     string
		objects []corev1.ConfigMap
		want    []Record
	}{
		{
			name: "a sub_path shows the one file it names at mount_path itself",
			pod: `      volumes:
        - name: operator-route
          config_map:
            name: operator-route
            items: [{key: overlay.yml, path: overlay.yml}, {key: models.yml, path: models.yml}, {key: sol.md, path: agents/sol.md}]
      volume_mounts:
        - {volume: operator-route, mount_path: /home/legion/.omp/models.yml, sub_path: models.yml}
        - {volume: operator-route, mount_path: /etc/legion/sol.md, sub_path: agents/sol.md}
`,
			objects: []corev1.ConfigMap{configMap("operator-route", map[string]string{"overlay.yml": "o", "models.yml": "m", "sol.md": "s", "retired": "r"}, nil)},
			want: []Record{
				file("operator-route", "models.yml", "/home/legion/.omp/models.yml", "m"),
				file("operator-route", "sol.md", "/etc/legion/sol.md", "s"),
			},
		},
		{
			name: "a directory mount shows each item at mount_path joined with its path",
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: nested/models.yml}, {key: blob, path: blob.bin}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`,
			objects: []corev1.ConfigMap{configMap("operator-route", map[string]string{"models.yml": "m", "unlisted": "u"}, map[string][]byte{"blob": []byte(blob)})},
			want: []Record{
				file("operator-route", "models.yml", "/etc/route/nested/models.yml", "m"),
				file("operator-route", "blob", "/etc/route/blob.bin", blob),
			},
		},
		{
			name: "a whole-map mount shows every key of data and binaryData under its own name",
			pod: `      volumes:
        - name: kubeconfigs
          config_map: {name: legion-kubeconfigs}
      volume_mounts:
        - {volume: kubeconfigs, mount_path: /etc/legion/kubeconfigs}
        - {volume: kubeconfigs, mount_path: /etc/central, sub_path: central}
`,
			objects: []corev1.ConfigMap{configMap("legion-kubeconfigs", map[string]string{"central": "apiVersion: v1\n", "empty": ""}, map[string][]byte{"raw": {0xff, 0x00, 0x01}})},
			want: []Record{
				file("legion-kubeconfigs", "central", "/etc/legion/kubeconfigs/central", "apiVersion: v1\n"),
				file("legion-kubeconfigs", "empty", "/etc/legion/kubeconfigs/empty", ""),
				file("legion-kubeconfigs", "raw", "/etc/legion/kubeconfigs/raw", "\xff\x00\x01"),
				file("legion-kubeconfigs", "central", "/etc/central", "apiVersion: v1\n"),
			},
		},
		{
			name: "a projected volume's ConfigMap sources, and neither its token, its Secret nor kube-root-ca.crt",
			pod: `      volumes:
        - name: kube-api
          projected:
            sources:
              - service_account_token: {path: token, expiration_seconds: 3600}
              - config_map: {name: kube-root-ca.crt, items: [{key: ca.crt, path: ca.crt}]}
              - config_map: {name: legion-kube-namespace, items: [{key: namespace, path: namespace}]}
              - secret: {name: credentials, items: [{key: key, path: key}]}
              - config_map: {name: operator-route, items: [{key: blob, path: binary/file}]}
      volume_mounts:
        - {volume: kube-api, mount_path: /var/run/secrets/kubernetes.io/serviceaccount}
        - {volume: kube-api, mount_path: /etc/projected-bin, sub_path: binary/file}
`,
			objects: []corev1.ConfigMap{
				configMap("legion-kube-namespace", map[string]string{"namespace": "builds"}, nil),
				configMap("operator-route", nil, map[string][]byte{"blob": []byte(blob)}),
			},
			want: []Record{
				file("legion-kube-namespace", "namespace", "/var/run/secrets/kubernetes.io/serviceaccount/namespace", "builds"),
				file("operator-route", "blob", "/var/run/secrets/kubernetes.io/serviceaccount/binary/file", blob),
				file("operator-route", "blob", "/etc/projected-bin", blob),
			},
		},
		{
			name: "a Secret volume and a share consume nothing",
			pod: `      volumes:
        - name: model-key
          secret: {name: legion-acme-providers, items: [{key: KEY, path: key}]}
        - {name: team-share, persistent_volume_claim: {name: team-share}}
      volume_mounts:
        - {volume: model-key, mount_path: /var/run/model-key}
        - {volume: team-share, mount_path: /mnt/team}
`,
		},
		{
			name: "the legion.yaml key consumes nothing, whole-map or named",
			pod: `      volumes:
        - name: whole
          config_map: {name: legion}
        - name: named
          config_map: {name: legion, items: [{key: legion.yaml, path: legion.yaml}, {key: overlay.yml, path: overlay.yml}]}
      volume_mounts:
        - {volume: whole, mount_path: /etc/legion-config}
        - {volume: named, mount_path: /etc/legion-named}
`,
			objects: []corev1.ConfigMap{configMap("legion", map[string]string{"legion.yaml": "project: ACME\n", "overlay.yml": "o"}, nil)},
			want: []Record{
				file("legion", "overlay.yml", "/etc/legion-config/overlay.yml", "o"),
				file("legion", "overlay.yml", "/etc/legion-named/overlay.yml", "o"),
			},
		},
		{
			name: "a sub_path that names no projected file, and a volume no mount mounts, consume nothing",
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
        - name: unused
          config_map: {name: absent-and-unmounted}
      volume_mounts:
        - {volume: route, mount_path: /etc/other.yml, sub_path: other.yml}
`,
			objects: []corev1.ConfigMap{configMap("operator-route", map[string]string{"models.yml": "m"}, nil)},
		},
		{
			name: "a sub_path of . mounts the whole volume",
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route, sub_path: .}
`,
			objects: []corev1.ConfigMap{configMap("operator-route", map[string]string{"models.yml": "m"}, nil)},
			want:    []Record{file("operator-route", "models.yml", "/etc/route/models.yml", "m")},
		},
		{
			name: "a ConfigMap of the same name in another namespace is not the pods'",
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`,
			objects: func() []corev1.ConfigMap {
				other := configMap("operator-route", map[string]string{"models.yml": "theirs"}, nil)
				other.Namespace = "legion-other"
				return []corev1.ConfigMap{other, configMap("operator-route", map[string]string{"models.yml": "ours"}, nil)}
			}(),
			want: []Record{file("operator-route", "models.yml", "/etc/route/models.yml", "ours")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := loadPod(t, tc.pod)
			got, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, tc.objects)
			if err != nil {
				t.Fatalf("Records: %v", err)
			}
			want := slices.Clone(tc.want)
			sortRecords(want)
			if !sameRecords(got, want) {
				t.Errorf("Records =\n%+v\nwant, sorted,\n%+v", got, want)
			}
			if _, err := Digest(got); err != nil {
				t.Errorf("Digest of the records: %v", err)
			}
		})
	}
}

// Each refusal of the records: a ConfigMap a mount reads, or a key a mounted volume selects, that
// is missing, though a later source writes its path; a whole-map Secret after a ConfigMap file one
// of its keys could replace; a key in both data and binaryData, consumed or not; two ConfigMaps of
// one identity; a ConfigMap whose identity is not explicit; and each route the canonical records
// do not cover.
func TestRecordsRefuseWhatTheyCannotResolve(t *testing.T) {
	t.Parallel()
	const route = `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`
	routeMap := func() corev1.ConfigMap {
		return configMap("operator-route", map[string]string{"models.yml": "m", "retired": "r"}, nil)
	}
	for _, tc := range []struct {
		name    string
		pod     string
		objects []corev1.ConfigMap
		mount   func(*corev1.VolumeMount)
		want    error
	}{
		{name: "a mounted ConfigMap that is missing", pod: route, want: ErrMissingConfigMap},
		{name: "a mounted ConfigMap only another namespace holds", pod: route, want: ErrMissingConfigMap,
			objects: func() []corev1.ConfigMap {
				cm := routeMap()
				cm.Namespace = "legion-other"
				return []corev1.ConfigMap{cm}
			}()},
		{name: "a selected key that is missing", pod: route, want: ErrMissingKey,
			objects: []corev1.ConfigMap{configMap("operator-route", map[string]string{"retired": "r"}, nil)}},
		{name: "a selected key that is missing, at a path a later source writes", want: ErrMissingKey,
			objects: []corev1.ConfigMap{routeMap(), configMap("operator-models", map[string]string{"models.yml": "later"}, nil)},
			pod: `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: operator-route, items: [{key: absent, path: models.yml}]}
              - config_map: {name: operator-models}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`},
		{name: "a whole-map Secret after a ConfigMap file one of its keys could replace", want: ErrSecretShadow,
			objects: []corev1.ConfigMap{routeMap()},
			pod: `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
              - secret: {name: operator-keys}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`},
		{name: "a consumed key in both data and binaryData", pod: route, want: ErrDataAndBinaryData,
			objects: func() []corev1.ConfigMap {
				cm := routeMap()
				cm.BinaryData = map[string][]byte{"models.yml": {0}}
				return []corev1.ConfigMap{cm}
			}()},
		{name: "an unconsumed key in both data and binaryData", pod: route, want: ErrDataAndBinaryData,
			objects: func() []corev1.ConfigMap {
				cm := routeMap()
				cm.BinaryData = map[string][]byte{"retired": {0}}
				return []corev1.ConfigMap{cm}
			}()},
		{name: "two ConfigMaps of one namespace and name", pod: route, want: ErrDuplicateConfigMap,
			objects: []corev1.ConfigMap{routeMap(), routeMap()}},
		{name: "a ConfigMap with no namespace", pod: route, want: ErrConfigMapIdentity,
			objects: func() []corev1.ConfigMap { cm := routeMap(); cm.Namespace = ""; return []corev1.ConfigMap{cm} }()},
		{name: "a ConfigMap with no name", pod: route, want: ErrConfigMapIdentity,
			objects: func() []corev1.ConfigMap { cm := routeMap(); cm.Name = ""; return []corev1.ConfigMap{routeMap(), cm} }()},
		{name: "an object of another kind", pod: route, want: ErrConfigMapIdentity,
			objects: func() []corev1.ConfigMap { cm := routeMap(); cm.Kind = "Secret"; return []corev1.ConfigMap{cm} }()},
		{name: "an object of another apiVersion", pod: route, want: ErrConfigMapIdentity,
			objects: func() []corev1.ConfigMap { cm := routeMap(); cm.APIVersion = "v2"; return []corev1.ConfigMap{cm} }()},
		{name: "a subPathExpr", pod: route, want: ErrUncoveredRoute, objects: []corev1.ConfigMap{routeMap()},
			mount: func(m *corev1.VolumeMount) { m.SubPathExpr = "$(POD_NAME)" }},
		{name: "a sub_path naming a directory of projected files", want: ErrUncoveredRoute, objects: []corev1.ConfigMap{routeMap()},
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: nested/models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/nested, sub_path: nested}
`},
		{name: "a sub_path that is no clean relative path", want: ErrUncoveredRoute, objects: []corev1.ConfigMap{routeMap()},
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/models.yml, sub_path: ./models.yml}
`},
		{name: "a projected path that is no clean relative path", want: ErrUncoveredRoute, objects: []corev1.ConfigMap{routeMap()},
			pod: `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: nested/../models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := loadPod(t, tc.pod)
			if tc.mount != nil {
				tc.mount(&block.Pod.VolumeMounts[0])
			}
			if got, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, tc.objects); !errors.Is(err, tc.want) {
				t.Fatalf("Records = %+v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// Two mounts that show one key of one ConfigMap at one destination are two records of one
// identity, which Digest refuses rather than hashing one of them.
func TestRecordsOfOneIdentityReachDigestAsADuplicate(t *testing.T) {
	t.Parallel()
	block := loadPod(t, `      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
        - {volume: route, mount_path: /etc/route/models.yml, sub_path: models.yml}
`)
	records, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts,
		[]corev1.ConfigMap{configMap("operator-route", map[string]string{"models.yml": "m"}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Digest(records); !errors.Is(err, ErrDuplicateRecord) {
		t.Fatalf("Digest = %v, want %v", err, ErrDuplicateRecord)
	}
}

// A volume shows one file at each path, the one its last source to name the path writes, as the
// kubelet writes a projected volume. The API server refuses two explicit paths that collide, but not
// a whole-map source's key that another source also writes, since it cannot know the keys. So two
// whole-map sources holding one key give the records the later source's file alone, and swapping
// the two sources, which changes the file the pod reads, changes the digest. A later item, or a
// later source of another kind (a service-account token or a Secret's item here), at a whole-map
// key's path replaces that file, which then contributes nothing, and no Secret value is hashed. A
// whole-map Secret before every ConfigMap file, or after a ConfigMap file in a subdirectory, which
// no key can name, leaves each ConfigMap file in the records; after one a key could name, it is
// refused (TestRecordsRefuseWhatTheyCannotResolve), save where TestAWholeMapSecretLeavesAFileItCannotReplace
// says.
func TestALaterSourceReplacesAFileAtItsPath(t *testing.T) {
	t.Parallel()
	objects := []corev1.ConfigMap{
		configMap("route-a", map[string]string{"models.yml": "from a", "only-a": "a"}, nil),
		configMap("route-b", map[string]string{"models.yml": "from b"}, nil),
	}
	projected := func(first, second string) string {
		return `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: ` + first + `}
              - config_map: {name: ` + second + `}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`
	}
	digestOf := func(pod string, want []Record) string {
		t.Helper()
		block := loadPod(t, pod)
		got, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, objects)
		if err != nil {
			t.Fatalf("Records: %v", err)
		}
		want = slices.Clone(want)
		sortRecords(want)
		if !sameRecords(got, want) {
			t.Errorf("Records =\n%+v\nwant, sorted,\n%+v", got, want)
		}
		digest, err := Digest(got)
		if err != nil {
			t.Fatalf("Digest: %v", err)
		}
		return digest
	}
	bLast := digestOf(projected("route-a", "route-b"), []Record{
		file("route-b", "models.yml", "/etc/route/models.yml", "from b"),
		file("route-a", "only-a", "/etc/route/only-a", "a"),
	})
	aLast := digestOf(projected("route-b", "route-a"), []Record{
		file("route-a", "models.yml", "/etc/route/models.yml", "from a"),
		file("route-a", "only-a", "/etc/route/only-a", "a"),
	})
	if aLast == bLast {
		t.Errorf("swapping the two sources of models.yml left the digest at %s, though the pod reads another file", aLast)
	}
	digestOf(`      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a}
              - config_map: {name: route-b, items: [{key: models.yml, path: only-a}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`, []Record{
		file("route-a", "models.yml", "/etc/route/models.yml", "from a"),
		file("route-b", "models.yml", "/etc/route/only-a", "from b"),
	})
	digestOf(`      volumes:
        - name: kube-api
          projected:
            sources:
              - config_map: {name: route-a}
              - service_account_token: {path: only-a}
      volume_mounts:
        - {volume: kube-api, mount_path: /var/run/kube-api}
`, []Record{file("route-a", "models.yml", "/var/run/kube-api/models.yml", "from a")})
	digestOf(`      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a}
              - secret: {name: operator-keys, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`, []Record{file("route-a", "only-a", "/etc/route/only-a", "a")})
	digestOf(`      volumes:
        - name: route
          projected:
            sources:
              - secret: {name: operator-keys}
              - config_map: {name: route-a, items: [{key: models.yml, path: models.yml}]}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`, []Record{file("route-a", "models.yml", "/etc/route/models.yml", "from a")})
	digestOf(`      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a, items: [{key: models.yml, path: conf/models.yml}]}
              - secret: {name: operator-keys}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`, []Record{file("route-a", "models.yml", "/etc/route/conf/models.yml", "from a")})
}

// A whole-map Secret after a ConfigMap file is refused only where it may have replaced a file a
// mount shows (ErrSecretShadow). Each row here resolves instead: a path no Secret key can name,
// since it holds a space; a path a later ConfigMap writes again, which wins whatever keys the
// Secret holds; and a volume whose one mount shows another file, through its sub_path.
func TestAWholeMapSecretLeavesAFileItCannotReplace(t *testing.T) {
	t.Parallel()
	objects := []corev1.ConfigMap{
		configMap("route-a", map[string]string{"models.yml": "from a", "only-a": "a"}, nil),
		configMap("route-b", map[string]string{"models.yml": "from b"}, nil),
	}
	for _, tc := range []struct {
		name string
		pod  string
		want Record
	}{
		{name: "a path with a space, which no Secret key can name",
			want: file("route-a", "models.yml", "/etc/route/model settings.yml", "from a"),
			pod: `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a, items: [{key: models.yml, path: "model settings.yml"}]}
              - secret: {name: operator-keys}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`},
		{name: "a path a later ConfigMap writes again",
			want: file("route-b", "models.yml", "/etc/route/models.yml", "from b"),
			pod: `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a, items: [{key: models.yml, path: models.yml}]}
              - secret: {name: operator-keys}
              - config_map: {name: route-b}
      volume_mounts:
        - {volume: route, mount_path: /etc/route}
`},
		{name: "a file no mount shows",
			want: file("route-a", "only-a", "/etc/only-a", "a"),
			pod: `      volumes:
        - name: route
          projected:
            sources:
              - config_map: {name: route-a, items: [{key: models.yml, path: models.yml}, {key: only-a, path: conf/only-a}]}
              - secret: {name: operator-keys}
      volume_mounts:
        - {volume: route, mount_path: /etc/only-a, sub_path: conf/only-a}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := loadPod(t, tc.pod)
			got, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, objects)
			if err != nil || !sameRecords(got, []Record{tc.want}) {
				t.Fatalf("Records = %+v, %v, want [%+v]", got, err, tc.want)
			}
		})
	}
}
