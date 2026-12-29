package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

func cmdEnroll(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, map[string]bool{
		"runtime-id": true, "thumbprint": true, "session-id": true,
		"service": true, "out": true, "pod-token-file": true, "projects": true,
	})
	flags := newFlagSet("enroll", stderr)
	runtimeID := flags.String("runtime-id", "", "this runtime's stable id")
	thumbprint := flags.String("thumbprint", "", "the signing key's RFC 7638 thumbprint")
	sessionID := flags.String("session-id", "", "the agent session the broker notifies if one of this session's pending requests expires")
	helperFlag := flags.Bool("helper", false, "enroll through this machine's agent-secrets-helper, which holds its launcher credential (required without --pod: a launcher credential is a key held only by a helper or a launcher, never a token this CLI could read)")
	podFlag := flags.Bool("pod", false, "enroll this Kubernetes pod with the projected service-account token its own kubelet mounts")
	service := flags.String("service", "", "--pod: the broker-side service this pod's service account logs in as; unset, the pod logs in as a person's pod, which acts for the person its owner label names")
	podTokenFile := flags.String("pod-token-file", defaultPodTokenFile, "--pod: a pod's projected service-account token file")
	out := flags.String("out", "", "--pod: the directory holding key.pem and enrollment; AGENT_SECRETS_KEY_DIR when not given")
	projectsFlag := flags.String("projects", "", "the Dispatch projects the session or the person's pod works on, project keys separated by spaces (\"PRIV CORE\"); default "+cipherclient.ProjectsVar)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if !flagGiven(flags, "out") {
		*out = os.Getenv("AGENT_SECRETS_KEY_DIR")
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "enroll")
	}
	if *podFlag && *helperFlag {
		fmt.Fprintln(stderr, "agent-secrets enroll: --pod and --helper are mutually exclusive: a pod proves who it is with its own projected token, and needs no machine login")
		return exitUsageError
	}
	if *podFlag {
		for _, name := range []string{"runtime-id", "thumbprint", "session-id"} {
			if flagGiven(flags, name) {
				fmt.Fprintf(stderr, "agent-secrets enroll: --%s is --helper's and --pod takes none of it: a pod's runtime id is the pod UID of the token it presents, its thumbprint is the key this writes into --out, and it registers no agent session\n", name)
				return exitUsageError
			}
		}
	} else if !*helperFlag {
		fmt.Fprintln(stderr, "agent-secrets enroll: --helper is required (this CLI enrolls a session key only through the local agent-secrets-helper socket; a Kubernetes pod enrolls itself with --pod)")
		return exitUsageError
	}
	projects, err := sessionProjectsFlag(*projectsFlag, flags)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets enroll: %v\n", err)
		return exitUsageError
	}
	if *podFlag {
		return cmdEnrollPod(*service, *podTokenFile, *out, podProjects{keys: projects, flag: flagGiven(flags, "projects")}, stdout, stderr)
	}
	return cmdEnrollHelper(clock.Real(), *runtimeID, *thumbprint, *sessionID, projects, stdout, stderr)
}

func cmdEnrollHelper(clk clock.Clock, runtimeID, thumbprint, sessionID string, projects []string, stdout, stderr io.Writer) int {
	if runtimeID == "" || thumbprint == "" {
		fmt.Fprintln(stderr, "agent-secrets enroll: --helper needs --runtime-id and --thumbprint")
		return exitUsageError
	}
	dir := os.Getenv("AGENT_SECRETS_KEY_DIR")
	if dir == "" {
		fmt.Fprintln(stderr, "agent-secrets enroll: AGENT_SECRETS_KEY_DIR is required")
		return exitUsageError
	}
	const keyDirNamed = "the directory AGENT_SECRETS_KEY_DIR names"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "agent-secrets enroll: make %s: %v\n", keyDirNamed, redact.File(err))
		return 1
	}
	sock, _ := helperSocket()
	var sessionIDPtr *string
	if sessionID != "" {
		sessionIDPtr = &sessionID
	}
	resp, err := enrollRetryingDrain(clk, sock, helper.Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: thumbprint, SessionID: sessionIDPtr, Projects: projects})
	if errors.Is(err, helper.ErrNoReply) {
		fmt.Fprintf(stderr, "agent-secrets enroll: the helper gave no answer (%v). So it is not known if the broker made the enrollment. Run the same command again: if the broker made the enrollment, the command gets that enrollment.\n", err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets enroll: %v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(stderr, "agent-secrets enroll: %s: %s\n", resp.Code, resp.Error)
		return 1
	}
	path := filepath.Join(dir, enrollmentFile)
	if err := writeFileAtomic(path, []byte(resp.EnrollmentID+"\n")); err != nil {
		fmt.Fprintf(stderr, "agent-secrets enroll: the broker made enrollment %s, but this command could not write its id to %s in %s: %v\n", redact.OneLine(resp.EnrollmentID), enrollmentFile, keyDirNamed, redact.File(err))
		return 1
	}
	fmt.Fprintln(stdout, redact.OneLine(resp.EnrollmentID))
	return 0
}

var enrollDrainWait = helper.BrokerCallWait

func enrollRetryingDrain(clk clock.Clock, sock string, req helper.Request) (helper.Response, error) {
	deadline := clk.Now().Add(enrollDrainWait)
	for {
		ctx, cancel := clk.WithTimeout(context.Background(), helper.BrokerCallWait)
		resp, err := helper.CallContext(ctx, sock, req)
		cancel()
		if err != nil || resp.OK || resp.Code != helper.CodeDraining || !clk.Now().Before(deadline) {
			return resp, err
		}
		_ = clk.Sleep(context.Background(), 250*time.Millisecond)
	}
}

func cmdUnenroll(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, map[string]bool{"enrollment": true})
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "unenroll")
	}
	flags := newFlagSet("unenroll", stderr)
	enrollmentID := flags.String("enrollment", "", "the enrollment id to revoke")
	helperFlag := flags.Bool("helper", false, "unenroll through the local agent-secrets-helper socket")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if !*helperFlag {
		fmt.Fprintln(stderr, "agent-secrets unenroll: --helper is required (this CLI unenrolls only through the local agent-secrets-helper socket)")
		return exitUsageError
	}
	if *enrollmentID == "" {
		fmt.Fprintln(stderr, "agent-secrets unenroll: --enrollment is required")
		return exitUsageError
	}
	return cmdUnenrollHelper(*enrollmentID, stderr)
}

func cmdUnenrollHelper(enrollmentID string, stderr io.Writer) int {
	sock, _ := helperSocket()
	resp, err := helper.Call(sock, helper.Request{Op: "unenroll-session-key", EnrollmentID: enrollmentID}, helper.BrokerCallWait)
	if errors.Is(err, helper.ErrNoReply) {
		fmt.Fprintf(stderr, "agent-secrets unenroll: the helper gave no answer (%v). So it is not known if the broker revoked the enrollment. It is safe to run the same command again.\n", err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets unenroll: %v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(stderr, "agent-secrets unenroll: %s: %s\n", resp.Code, resp.Error)
		return 1
	}
	return 0
}
