package config

import (
	"strings"
	"testing"
)

func TestTheOperatorLaunchesTheControllerUnlessTheFileSaysTheDaemonDoes(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.ControllerLaunch != ControllerLaunchOperator {
		t.Fatalf("ControllerLaunch = %q with no controller key, want %q", cfg.ControllerLaunch, ControllerLaunchOperator)
	}
	for _, value := range []ControllerLaunch{ControllerLaunchOperator, ControllerLaunchDaemon} {
		for runtime, file := range map[string]string{"kubernetes": kubernetesFile, "tmux": minimalFile} {
			cfg, err := LoadForValidation(writeConfigFile(t, "controller: "+string(value)+"\n"+file), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation with controller: %s under %s: %v", value, runtime, err)
			}
			if cfg.ControllerLaunch != value {
				t.Errorf("ControllerLaunch under %s = %q, want %q", runtime, cfg.ControllerLaunch, value)
			}
		}
	}
}

func TestTheControllerKeyIsRefusedWhereTheDaemonCannotLaunchOne(t *testing.T) {
	const noDispatch = "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"neither launcher", "controller: pod\n" + kubernetesFile, `controller must be 'operator' or 'daemon' (got "pod")`},
		{"blank", "controller: \"\"\n" + kubernetesFile, "controller has no key's shape (" + keyShapeWords + "): it must be 'operator' or 'daemon'"},
		{"under tmux with no Dispatch", "controller: daemon\n" + noDispatch, "controller: daemon needs dispatch_url: the controller the daemon launches works the project's Dispatch issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

func TestTheControllersPodIsSizedOnlyWhereTheDaemonLaunchesIt(t *testing.T) {
	const sized = "    resources: {controller: {cpu: 2, memory: 8Gi}}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, "controller: daemon\n"+kubernetesFile+sized), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation with the controller's resources under controller: daemon: %v", err)
	}
	want := Reservation{CPU: "2", CPURequest: "2", Memory: "8Gi", MemoryRequest: "8Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "1Gi"}
	if got := cfg.Runtime.Kubernetes.Resources.Controller; got != want {
		t.Errorf("the controller's resources = %+v, want %+v", got, want)
	}
	for _, launch := range []string{"", "controller: operator\n"} {
		cfg, err := LoadForValidation(writeConfigFile(t, launch+kubernetesFile), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with %q and no resources key: %v", launch, err)
		}
		if got, want := cfg.Runtime.Kubernetes.Resources.Controller, DefaultResources().Controller; got != want {
			t.Errorf("with %q the controller's default reservation = %+v, want %+v", launch, got, want)
		}
	}
	for name, body := range map[string]string{
		"no controller key":        kubernetesFile + sized,
		"controller: operator":     "controller: operator\n" + kubernetesFile + sized,
		"an entry setting nothing": kubernetesFile + "    resources: {controller: {}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, body), noEnv)
			const want = "runtime.kubernetes.resources.controller sizes the pod of the controller the daemon launches, and controller: operator launches none"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, want)
			}
		})
	}
}

func TestTheControllersServiceAccountIsReadOnlyWhereTheDaemonLaunchesIt(t *testing.T) {
	const named = "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, "controller: daemon\n"+kubernetesFile+named), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation with the controller's account under controller: daemon: %v", err)
	}
	if pod := cfg.Runtime.Kubernetes.Pod; pod.ServiceAccount != "legion-worker" || pod.ControllerServiceAccount != "legion-controller" {
		t.Errorf("the pod block settled as %+v, want service_account legion-worker and controller_service_account legion-controller", pod)
	}
	for _, launch := range []string{"", "controller: operator\n", "controller: daemon\n"} {
		cfg, err := LoadForValidation(writeConfigFile(t, launch+kubernetesFile+"    pod: {service_account: legion-worker}\n"), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with %q and no controller account: %v", launch, err)
		}
		if pod := cfg.Runtime.Kubernetes.Pod; pod.ServiceAccount != "legion-worker" || pod.ControllerServiceAccount != "" {
			t.Errorf("with %q the pod block settled as %+v, want service_account legion-worker and no controller account", launch, pod)
		}
	}
	const refusal = "runtime.kubernetes.pod.controller_service_account names the ServiceAccount of the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key"
	for name, tc := range map[string]struct{ body, want string }{
		"no controller key":    {kubernetesFile + named, refusal},
		"controller: operator": {"controller: operator\n" + kubernetesFile + named, refusal},
		"no pods' account":     {"controller: operator\n" + kubernetesFile + "    pod: {controller_service_account: legion-controller}\n", refusal},
		"blank":                {"controller: daemon\n" + kubernetesFile + "    pod: {controller_service_account: \" \"}\n", "runtime.kubernetes.pod.controller_service_account must not be empty"},
		"a placeholder": {"controller: daemon\n" + kubernetesFile + "    pod: {controller_service_account: \"${CONTROLLER_SERVICE_ACCOUNT}\"}\n",
			`runtime.kubernetes.pod.controller_service_account is an unfilled placeholder: put the ServiceAccount the controller's pod runs as in its place`},
		"no ServiceAccount's name": {"controller: daemon\n" + kubernetesFile + "    pod: {controller_service_account: Legion_Controller}\n",
			`runtime.kubernetes.pod.controller_service_account is no ServiceAccount's name`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
