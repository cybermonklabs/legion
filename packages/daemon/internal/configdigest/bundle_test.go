package configdigest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	routeAfterDigest = "8492ec18da4bd1113842fa7fbe34674727ab3491cc55db13c4f4ce0ead161178"
	kubeAfterDigest  = "51197085610c4f8c8d45a1c8d270518d1ddd3c1a9a2a707129c27cb0b4d62e5c"
	shortenedDigest  = "954730eaa109a9eaf724d1b64e817f4fd81cc939624cf581f19b5eca9b8cfa9f"
)

// These are the producer's file forms, written without marshaling the validator's types:
// a manifest with flat after entries, Kubernetes ConfigMaps with base64 binaryData, and references
// without values. The before payload contains exactly the three canonical vector records.
const bundleManifest = `{
  "schema_version": 1,
  "project": "ACME",
  "producer_commit": "0123456789abcdef0123456789abcdef01234567",
  "before": {
    "legion_yaml": "before-legion.yaml",
    "configmaps": "before-configmaps.json",
    "inputs": "before-inputs.json"
  },
  "after": [
    {
      "family": "operator-route",
      "legion_yaml": "after-operator-route-legion.yaml",
      "configmaps": "after-operator-route-configmaps.json",
      "inputs": "after-operator-route-inputs.json"
    },
    {
      "family": "kubeconfigs",
      "legion_yaml": "after-kubeconfigs-legion.yaml",
      "configmaps": "after-kubeconfigs-configmaps.json",
      "inputs": "after-kubeconfigs-inputs.json"
    }
  ]
}
`

const bundleConfigMaps = `[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"operator-route","namespace":"legion-acme","creationTimestamp":null,"labels":{"keep":"metadata"}},"data":{"models.json":"{\"default\":\"m1\"}\n","retired":"keep the full object","legion.yaml":"not a pod input"},"binaryData":{"blob.bin":"AAEC/w=="},"immutable":true},{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"legion-kubeconfigs","namespace":"legion-acme","creationTimestamp":null},"data":{"central":"apiVersion: v1\n"}}]`

const centralReference = `{"namespace":"legion-acme","configmap":"legion-kubeconfigs","key":"central","destination_kind":"file","destination":"/etc/legion/kubeconfigs/central"}`
const blobReference = `{"namespace":"legion-acme","configmap":"operator-route","key":"blob.bin","destination_kind":"file","destination":"/etc/legion/route/blob.bin"}`
const modelsReference = `{"namespace":"legion-acme","configmap":"operator-route","key":"models.json","destination_kind":"file","destination":"/etc/legion/route/models.json"}`
const bundleInputs = `[` + centralReference + `,` + blobReference + `,` + modelsReference + `]`

const bundlePod = `      config_digest: ` + threeVector + `
      env: {PI_CONFIG_FILES: /etc/legion/route/models.json}
      volumes:
        - name: route
          config_map: {name: operator-route, items: [{key: models.json, path: models.json}, {key: blob.bin, path: binary/blob}]}
        - name: kubeconfigs
          config_map: {name: legion-kubeconfigs}
        - name: kube-api
          projected:
            sources:
              - service_account_token: {path: token}
              - config_map: {name: kube-root-ca.crt, items: [{key: ca.crt, path: ca.crt}]}
        - name: credentials
          secret: {name: model-key}
      volume_mounts:
        - {volume: route, mount_path: /etc/legion/route/models.json, sub_path: models.json}
        - {volume: route, mount_path: /etc/legion/route/blob.bin, sub_path: binary/blob}
        - {volume: kubeconfigs, mount_path: /etc/legion/kubeconfigs}
        - {volume: kube-api, mount_path: /var/run/secrets/kubernetes.io/serviceaccount}
        - {volume: credentials, mount_path: /var/run/model-key}
`

func bundleFiles() map[string]string {
	beforeYAML := blockHeader + "    pod:\n" + bundlePod
	return map[string]string{
		"bundle.json":                          bundleManifest,
		"before-legion.yaml":                   beforeYAML,
		"before-configmaps.json":               bundleConfigMaps,
		"before-inputs.json":                   bundleInputs,
		"after-operator-route-legion.yaml":     strings.Replace(beforeYAML, threeVector, routeAfterDigest, 1),
		"after-operator-route-configmaps.json": strings.Replace(bundleConfigMaps, `m1`, `m2`, 1),
		"after-operator-route-inputs.json":     bundleInputs,
		"after-kubeconfigs-legion.yaml":        strings.Replace(beforeYAML, threeVector, kubeAfterDigest, 1),
		"after-kubeconfigs-configmaps.json":    strings.Replace(bundleConfigMaps, `apiVersion: v1`, `apiVersion: v2`, 1),
		"after-kubeconfigs-inputs.json":        bundleInputs,
	}
}

func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	directory := t.TempDir()
	for name, contents := range files {
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(directory, "bundle.json")
}

func replaceFile(t *testing.T, files map[string]string, name, old, replacement string) {
	t.Helper()
	if !strings.Contains(files[name], old) {
		t.Fatalf("fixture %s has no %q to replace", name, old)
	}
	files[name] = strings.Replace(files[name], old, replacement, 1)
}

func TestReadBundleValidatesTheProducerFileForms(t *testing.T) {
	t.Parallel()
	files := bundleFiles()
	// Reference order is not identity: a producer may list the selected inputs in another order.
	files["after-kubeconfigs-inputs.json"] = `[` + modelsReference + `,` + centralReference + `,` + blobReference + `]`
	bundle, err := ReadBundle(writeBundle(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Manifest.SchemaVersion != 1 || bundle.Manifest.Project != "ACME" || bundle.Manifest.ProducerCommit != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("manifest = %+v", bundle.Manifest)
	}
	if bundle.Before.Digest != threeVector || len(bundle.After) != 2 || bundle.After[0].Digest != routeAfterDigest || bundle.After[1].Digest != kubeAfterDigest {
		t.Fatalf("validated digests = %s, %+v", bundle.Before.Digest, bundle.After)
	}
	for i, payload := range append([]Payload{bundle.Before}, bundle.After...) {
		want := vectorRecords()
		switch i {
		case 1:
			want[0].Value = []byte("{\"default\":\"m2\"}\n")
		case 2:
			want[1].Value = []byte("apiVersion: v2\n")
		}
		sortRecords(want)
		if !sameRecords(payload.Records, want) {
			t.Errorf("payload %d records = %+v, want %+v", i, payload.Records, want)
		}
	}
	if bundle.Manifest.After[0].Family != "operator-route" || bundle.Manifest.After[1].Family != "kubeconfigs" {
		t.Errorf("after order = %+v", bundle.Manifest.After)
	}
}

func TestReadBundleRefusesEachInvalidBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, old, replacement string
		want                         error
	}{
		{"schema version", "bundle.json", `"schema_version": 1`, `"schema_version": 2`, ErrSchemaVersion},
		{"missing project", "bundle.json", `"project": "ACME"`, `"project": ""`, ErrMissingField},
		{"missing producer commit", "bundle.json", `"producer_commit": "0123456789abcdef0123456789abcdef01234567"`, `"producer_commit": ""`, ErrMissingField},
		{"missing family", "bundle.json", `"family": "operator-route"`, `"family": ""`, ErrMissingField},
		{"duplicate family", "bundle.json", `"family": "kubeconfigs"`, `"family": "operator-route"`, ErrDuplicateFamily},
		{"absolute payload path", "bundle.json", `"before-legion.yaml"`, `"/before-legion.yaml"`, ErrPayloadPath},
		{"parent payload path", "bundle.json", `"before-configmaps.json"`, `"../before-configmaps.json"`, ErrPayloadPath},
		{"internal parent payload element", "bundle.json", `"before-inputs.json"`, `"nested/../before-inputs.json"`, ErrPayloadPath},
		{"missing payload path", "bundle.json", `"before-inputs.json"`, `""`, ErrPayloadPath},
		{"unsafe last after path", "bundle.json", `"after-kubeconfigs-inputs.json"`, `"../outside.json"`, ErrPayloadPath},
		{"unknown manifest field", "bundle.json", `"schema_version": 1`, `"unknown": true, "schema_version": 1`, ErrMalformedJSON},
		{"unknown before field", "bundle.json", `"before": {`, `"before": {"unknown": true,`, ErrMalformedJSON},
		{"unknown after field", "bundle.json", `"family": "kubeconfigs"`, `"unknown": true, "family": "kubeconfigs"`, ErrMalformedJSON},
		{"reference carries a value", "before-inputs.json", `"key":"central"`, `"key":"central","value":"not a reference"`, ErrMalformedJSON},
		{"null references", "before-inputs.json", bundleInputs, `null`, ErrMalformedJSON},
		{"null ConfigMaps", "before-configmaps.json", bundleConfigMaps, `null`, ErrMalformedJSON},
		{"trailing JSON value", "before-inputs.json", bundleInputs, bundleInputs + ` {}`, ErrMalformedJSON},
		{"unknown ConfigMap field", "before-configmaps.json", `"immutable":true`, `"unknown":true`, ErrMalformedJSON},
		{"malformed base64", "before-configmaps.json", `AAEC/w==`, `not base64`, ErrMalformedJSON},
		{"invalid UTF-8", "before-inputs.json", `central`, "centr\xffal", ErrMalformedJSON},
		{"ConfigMap without namespace", "before-configmaps.json", `"namespace":"legion-acme"`, `"namespace":""`, ErrConfigMapIdentity},
		{"ConfigMap without name", "before-configmaps.json", `"name":"operator-route"`, `"name":""`, ErrConfigMapIdentity},
		{"wrong apiVersion", "before-configmaps.json", `"apiVersion":"v1"`, `"apiVersion":"v2"`, ErrConfigMapIdentity},
		{"wrong kind", "before-configmaps.json", `"kind":"ConfigMap"`, `"kind":"Secret"`, ErrConfigMapIdentity},
		{"duplicate ConfigMap", "before-configmaps.json", `]`, `,{"apiVersion":"v1","kind":"ConfigMap","metadata":{"namespace":"legion-acme","name":"operator-route"}}]`, ErrDuplicateConfigMap},
		{"key in both maps", "before-configmaps.json", `"binaryData":{"blob.bin":"AAEC/w=="}`, `"binaryData":{"blob.bin":"AAEC/w==","models.json":"eA=="}`, ErrDataAndBinaryData},
		{"missing consumed object", "before-configmaps.json", `"name":"operator-route"`, `"name":"other"`, ErrMissingConfigMap},
		{"missing consumed key", "before-configmaps.json", `"models.json":`, `"other.json":`, ErrMissingKey},
		{"omitted input", "before-inputs.json", `,` + modelsReference, ``, ErrOmittedInput},
		{"unconsumed reference", "before-inputs.json", `]`, `,{"namespace":"legion-acme","configmap":"operator-route","key":"retired","destination_kind":"file","destination":"/etc/retired"}]`, ErrUnconsumedInput},
		{"wrong destination", "before-inputs.json", `"destination":"/etc/legion/route/models.json"`, `"destination":"/etc/legion/route/models.json/models.json"`, ErrUnconsumedInput},
		{"duplicate reference", "before-inputs.json", `]`, `,` + modelsReference + `]`, ErrDuplicateReference},
		{"configured digest mismatch", "before-legion.yaml", threeVector, strings.Repeat("0", 64), ErrDigestMismatch},
		{"configured digest absent", "before-legion.yaml", "      config_digest: " + threeVector + "\n", "", ErrDigestMismatch},
		{"first after mismatch", "after-operator-route-configmaps.json", `m2`, `m3`, ErrDigestMismatch},
		{"last after omission", "after-kubeconfigs-inputs.json", `,` + modelsReference, ``, ErrOmittedInput},
		{"duplicate consumed identity", "before-legion.yaml", `        - {volume: kubeconfigs, mount_path: /etc/legion/kubeconfigs}`, `        - {volume: route, mount_path: /etc/legion/route}` + "\n" + `        - {volume: kubeconfigs, mount_path: /etc/legion/kubeconfigs}`, ErrDuplicateRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := bundleFiles()
			replaceFile(t, files, tc.file, tc.old, tc.replacement)
			if _, err := ReadBundle(writeBundle(t, files)); !errors.Is(err, tc.want) {
				t.Fatalf("ReadBundle = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestReadBundleRefusesAnOmissionBeforeComparingTheDigest(t *testing.T) {
	t.Parallel()
	files := bundleFiles()
	replaceFile(t, files, "before-inputs.json", `,`+modelsReference, "")
	replaceFile(t, files, "before-legion.yaml", threeVector, shortenedDigest)
	if _, err := ReadBundle(writeBundle(t, files)); !errors.Is(err, ErrOmittedInput) || errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("ReadBundle = %v, want an omitted-input refusal, not a digest refusal", err)
	}
}

func TestReadBundleChecksBeforeAndEveryAfterCase(t *testing.T) {
	t.Parallel()
	files := bundleFiles()
	replaceFile(t, files, "before-inputs.json", `,`+modelsReference, "")
	replaceFile(t, files, "after-operator-route-inputs.json", `]`, `,`+modelsReference+`]`)
	replaceFile(t, files, "after-kubeconfigs-legion.yaml", kubeAfterDigest, threeVector)
	_, err := ReadBundle(writeBundle(t, files))
	for _, want := range []error{ErrOmittedInput, ErrDuplicateReference, ErrDigestMismatch} {
		if !errors.Is(err, want) {
			t.Errorf("ReadBundle = %v, want %v from the whole bundle", err, want)
		}
	}
	for _, label := range []string{"before:", "after case operator-route:", "after case kubeconfigs:"} {
		if err == nil || !strings.Contains(err.Error(), label) {
			t.Errorf("ReadBundle = %v, want context %q", err, label)
		}
	}
}

func TestReadBundleUsesTheDaemonLoaderAndWritesNothing(t *testing.T) {
	t.Parallel()
	files := bundleFiles()
	manifest := writeBundle(t, files)
	// Production configurations need not supply the daemon's postgres environment or credentials
	// to this reader. The pod still gets all of the daemon loader's checks.
	replaceFile(t, files, "before-legion.yaml", "mount_path: /etc/legion/route/models.json", "mount_path: relative")
	if _, err := ReadBundle(writeBundle(t, files)); err == nil || !strings.Contains(err.Error(), "mount_path must be a clean absolute path") {
		t.Fatalf("ReadBundle = %v, want the daemon loader's mount-path refusal", err)
	}
	if _, err := ReadBundle(manifest); err != nil {
		t.Fatal(err)
	}
	original := bundleFiles()
	for name, want := range original {
		got, err := os.ReadFile(filepath.Join(filepath.Dir(manifest), name))
		if err != nil || string(got) != want {
			t.Errorf("validation changed %s: %v", name, err)
		}
	}
}

func TestReadBundleAcceptsEmptyProducerArrays(t *testing.T) {
	t.Parallel()
	files := bundleFiles()
	for name := range files {
		switch {
		case strings.HasSuffix(name, "-legion.yaml"):
			files[name] = blockHeader + "    pod:\n      config_digest: " + emptyVector + "\n      volumes: []\n      volume_mounts: []\n"
		case strings.HasSuffix(name, ".json") && name != "bundle.json":
			files[name] = `[]`
		}
	}
	bundle, err := ReadBundle(writeBundle(t, files))
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range append([]Payload{bundle.Before}, slices.Clone(bundle.After)...) {
		if payload.Digest != emptyVector || len(payload.Records) != 0 {
			t.Errorf("empty payload = %+v", payload)
		}
	}
}

func TestReadBundleRequiresAnAfterArray(t *testing.T) {
	t.Parallel()
	for name, contents := range map[string]string{
		"missing": `{"schema_version":1,"project":"ACME","producer_commit":"commit","before":{"legion_yaml":"before-legion.yaml","configmaps":"before-configmaps.json","inputs":"before-inputs.json"}}`,
		"null":    `{"schema_version":1,"project":"ACME","producer_commit":"commit","before":{"legion_yaml":"before-legion.yaml","configmaps":"before-configmaps.json","inputs":"before-inputs.json"},"after":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := bundleFiles()
			files["bundle.json"] = contents
			if _, err := ReadBundle(writeBundle(t, files)); !errors.Is(err, ErrMalformedJSON) {
				t.Fatalf("ReadBundle = %v, want the after-array refusal", err)
			}
		})
	}
}
