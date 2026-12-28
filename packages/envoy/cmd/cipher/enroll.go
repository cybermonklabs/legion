package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

func cmdEnroll(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, map[string]bool{
		"service": true, "out": true, "pod-token-file": true, "projects": true,
	})
	flags := newFlagSet("enroll", stderr)
	podFlag := flags.Bool("pod", false, "enroll this Kubernetes pod with the projected service-account token its own kubelet mounts (required)")
	service := flags.String("service", "", "--pod: the broker-side service this pod's service account logs in as; unset, the pod logs in as a person's pod, which acts for the person its owner label names")
	podTokenFile := flags.String("pod-token-file", defaultPodTokenFile, "--pod: a pod's projected service-account token file")
	out := flags.String("out", "", "--pod: the directory holding key.pem and enrollment; AGENT_SECRETS_KEY_DIR when not given")
	projectsFlag := flags.String("projects", "", "the Dispatch projects the person's pod works on, project keys separated by spaces (\"PRIV CORE\"); default "+cipherclient.ProjectsVar)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if !flagGiven(flags, "out") {
		*out = os.Getenv("AGENT_SECRETS_KEY_DIR")
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "enroll")
	}
	if !*podFlag {
		fmt.Fprintln(stderr, "agent-secrets enroll: --pod is required (a Kubernetes pod enrolls itself with the projected service-account token its kubelet mounts)")
		return exitUsageError
	}
	projects, err := sessionProjectsFlag(*projectsFlag, flags)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets enroll: %v\n", err)
		return exitUsageError
	}
	return cmdEnrollPod(*service, *podTokenFile, *out, podProjects{keys: projects, flag: flagGiven(flags, "projects")}, stdout, stderr)
}
