package config

import (
	"strings"
	"testing"
)

const (
	recordedSandboxName = "legion-example-controller"
	recordedReader      = "transcript-reader@example-project.iam.gserviceaccount.com"
)

func recordedPod(body string) string {
	return "    pod:\n      recorded_controller_sandbox: " + body + "\n"
}

func TestTheRecordedControllerOptInNamesItsSandboxAndReaderWhereTheDaemonLaunchesTheController(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, "controller: daemon\n"+kubernetesFile+
		recordedPod("{sandbox: "+recordedSandboxName+", reader_service_account: "+recordedReader+"}")), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation with the opt-in under controller: daemon: %v", err)
	}
	if pod := cfg.Runtime.Kubernetes.Pod; pod.RecordedControllerSandbox != recordedSandboxName || pod.RecordedReaderServiceAccount != recordedReader {
		t.Errorf("the pod block settled as %+v, want sandbox %s and reader %s", pod, recordedSandboxName, recordedReader)
	}
	for _, launch := range []string{"", "controller: operator\n", "controller: daemon\n"} {
		cfg, err := LoadForValidation(writeConfigFile(t, launch+kubernetesFile), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with %q and no opt-in: %v", launch, err)
		}
		if pod := cfg.Runtime.Kubernetes.Pod; pod.RecordedControllerSandbox != "" || pod.RecordedReaderServiceAccount != "" {
			t.Errorf("with %q and no opt-in the pod block settled as %+v, want neither recorded field", launch, pod)
		}
	}
	const key = "runtime.kubernetes.pod.recorded_controller_sandbox"
	whole := recordedPod("{sandbox: " + recordedSandboxName + ", reader_service_account: " + recordedReader + "}")
	daemon := "controller: daemon\n" + kubernetesFile
	for name, tc := range map[string]struct{ body, want string }{
		"no controller key":    {kubernetesFile + whole, key + " names the Sandbox of the controller the daemon launches, and controller: operator launches none"},
		"controller: operator": {"controller: operator\n" + kubernetesFile + whole, key + " names the Sandbox of the controller the daemon launches, and controller: operator launches none"},
		"a string":             {daemon + recordedPod(recordedSandboxName), key + " must be a mapping of sandbox and reader_service_account"},
		"no sandbox":           {daemon + recordedPod("{reader_service_account: "+recordedReader+"}"), key + ".sandbox is required"},
		"no reader":            {daemon + recordedPod("{sandbox: "+recordedSandboxName+"}"), key + ".reader_service_account is required"},
		"a Sandbox placeholder": {daemon + recordedPod(`{sandbox: "${CONTROLLER_SANDBOX}", reader_service_account: `+recordedReader+"}"),
			key + ".sandbox is an unfilled placeholder"},
		"a reader placeholder": {daemon + recordedPod("{sandbox: "+recordedSandboxName+`, reader_service_account: "${READER}"}`),
			key + ".reader_service_account is an unfilled placeholder"},
		"no Sandbox's name": {daemon + recordedPod("{sandbox: Legion_Controller, reader_service_account: "+recordedReader+"}"),
			"is no Sandbox's name"},
		"no service account's email": {daemon + recordedPod("{sandbox: "+recordedSandboxName+", reader_service_account: reader@example.com}"),
			key + ".reader_service_account is no Google service account's email"},
		"an unknown member": {daemon + recordedPod("{sandbox: "+recordedSandboxName+", reader_service_account: "+recordedReader+", instance: db}"),
			"unknown key " + key + ".instance"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
