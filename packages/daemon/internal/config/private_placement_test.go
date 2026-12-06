package config

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

const privateBlockKey = "runtime.kubernetes.private_placement"
const privateBlock = `    private_placement:
      namespace: legion-legsmoke
      pod:
        env: {PI_CONFIG_FILES: /etc/legion/route/private.yml}
        volumes:
          - name: private-route
            secret: {name: legion-legsmoke-route}
        volume_mounts:
          - {volume: private-route, mount_path: /etc/legion/route}
        service_account: legion-legsmoke
        controller_service_account: legion-legsmoke-controller
`

func TestLoadReadsThePrivatePlacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		private    bool
	}{
		{name: "the block", body: "controller: daemon\n" + kubernetesFile + privateBlock, private: true},
		{name: "no block", body: kubernetesFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			block := cfg.Runtime.Kubernetes
			if block.Namespace != "legion" || !reflect.DeepEqual(block.Pod, PodConfig{}) {
				t.Errorf("public block changed: namespace %q, pod %+v", block.Namespace, block.Pod)
			}
			if !tc.private {
				if block.PrivatePlacement != nil {
					t.Fatalf("absent block produced %+v", block.PrivatePlacement)
				}
				return
			}
			want := &PrivatePlacement{Namespace: "legion-legsmoke", Pod: PodConfig{
				Env:            map[string]string{"PI_CONFIG_FILES": "/etc/legion/route/private.yml"},
				Volumes:        []corev1.Volume{{Name: "private-route", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-legsmoke-route"}}}},
				VolumeMounts:   []corev1.VolumeMount{{Name: "private-route", MountPath: "/etc/legion/route", ReadOnly: true}},
				ServiceAccount: "legion-legsmoke", ControllerServiceAccount: "legion-legsmoke-controller",
			}}
			if !reflect.DeepEqual(block.PrivatePlacement, want) {
				t.Fatalf("private placement = %+v, want %+v", block.PrivatePlacement, want)
			}
		})
	}
}

func TestLoadRefusesAPrivatePlacementThatSharesThePublicOne(t *testing.T) {
	t.Parallel()
	const pod = privateBlockKey + ".pod"
	for _, tc := range []struct {
		name, old, new, public string
		operator               bool
		want                   []string
	}{
		{name: "the same namespace", old: "namespace: legion-legsmoke", new: "namespace: legion", want: []string{privateBlockKey + ".namespace", "runtime.kubernetes.namespace"}},
		{name: "the issue pods account", old: "service_account: legion-legsmoke\n", new: "service_account: legion-worker\n", public: "    pod: {service_account: legion-worker}\n", want: []string{pod + ".service_account", "runtime.kubernetes.pod.service_account"}},
		{name: "the public controller account", old: "controller_service_account: legion-legsmoke-controller", new: "controller_service_account: legion-controller", public: "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\n", want: []string{pod + ".controller_service_account", "runtime.kubernetes.pod.controller_service_account"}},
		{name: "the public cache account", old: "service_account: legion-legsmoke\n", new: "service_account: legion-cache\n", public: "    repository_cache: {bucket: example-legion-packs, service_account: legion-cache}\n", want: []string{pod + ".service_account", "runtime.kubernetes.repository_cache.service_account"}},
		{name: "the effective public default account", old: "controller_service_account: legion-legsmoke-controller", new: "controller_service_account: default", want: []string{pod + ".controller_service_account", "runtime.kubernetes.pod.service_account"}},
		{name: "no account", old: "        service_account: legion-legsmoke\n", want: []string{pod + ".service_account", "required"}},
		{name: "no controller account under controller daemon", old: "        controller_service_account: legion-legsmoke-controller\n", want: []string{pod + ".controller_service_account", "controller: daemon", "required"}},
		{name: "controller account under controller operator", operator: true, want: []string{pod + ".controller_service_account", "controller: operator"}},
		{name: "the block is not a mapping", old: privateBlock, new: "    private_placement: legion-legsmoke\n", want: []string{privateBlockKey, "mapping"}},
		{name: "an unknown member", old: "      namespace: legion-legsmoke\n", new: "      namespace: legion-legsmoke\n      zone: a\n", want: []string{privateBlockKey + ".zone", "unknown"}},
		{name: "no namespace", old: "      namespace: legion-legsmoke\n", want: []string{privateBlockKey + ".namespace", "required"}},
		{name: "pod is not a mapping", old: privateBlock, new: "    private_placement: {namespace: legion-legsmoke, pod: [env]}\n", want: []string{pod, "mapping"}},
		{name: "unknown pod member", old: "      pod:\n", new: "      pod:\n        containers: []\n", want: []string{pod + ".containers", "unknown"}},
		{name: "credential-shaped variable", old: "PI_CONFIG_FILES: /etc/legion/route/private.yml", new: "ANTHROPIC_API_KEY: sk-ant", want: []string{pod + ".env", "credential"}},
		{name: "volume with no source", old: "            secret: {name: legion-legsmoke-route}\n", want: []string{pod + ".volumes[0]", "exactly one", "secret"}},
		{name: "unknown source member", old: "secret: {name: legion-legsmoke-route}", new: "secret: {name: legion-legsmoke-route, mode: 1}", want: []string{pod + ".volumes[0].secret.mode", "unknown"}},
		{name: "mount of no volume", old: "{volume: private-route, mount_path:", new: "{volume: route, mount_path:", want: []string{pod + ".volume_mounts[0].volume", "route", pod + ".volumes"}},
		{name: "invalid account", old: "service_account: legion-legsmoke\n", new: "service_account: Legion_Private\n", want: []string{pod + ".service_account", "ServiceAccount"}},
		{name: "invalid controller account", old: "controller_service_account: legion-legsmoke-controller", new: "controller_service_account: legion_controller", want: []string{pod + ".controller_service_account", "legion_controller", "ServiceAccount"}},
		{name: "placeholder account", old: "service_account: legion-legsmoke\n", new: "service_account: ${PRIVATE_ACCOUNT}\n", want: []string{pod + ".service_account", "placeholder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := privateBlock
			if tc.old != "" {
				if !strings.Contains(block, tc.old) {
					t.Fatal("row replaces no input")
				}
				block = strings.Replace(block, tc.old, tc.new, 1)
			}
			controller := "controller: daemon\n"
			if tc.operator {
				controller = "controller: operator\n"
			}
			_, err := LoadForValidation(writeConfigFile(t, controller+kubernetesFile+tc.public+block), noEnv)
			if err == nil {
				t.Fatal("invalid private placement was accepted")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}
