package workspace

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

type gitTraceFile struct {
	read, write *os.File
}

// traceTransfer has git write a transfer's Trace2 events to a file of the runner's. A transfer whose environment
// already names a Trace2 event target keeps that target, and its failure is read from stderr.
func traceTransfer(child *exec.Cmd, argv []string) (*gitTraceFile, error) {
	if _, _, ok := gitTransfer(argv); !ok || environValue(child.Env, "GIT_TRACE2_EVENT") != "" {
		return nil, nil
	}
	read, err := os.CreateTemp("", "git-trace2-")
	if err != nil {
		return nil, fmt.Errorf("make the file git writes its transfer's events to: %w", err)
	}
	defer func() { _ = os.Remove(read.Name()) }()
	write, err := os.OpenFile(read.Name(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		_ = read.Close()
		return nil, fmt.Errorf("open the file git writes its transfer's events to: %w", err)
	}
	child.ExtraFiles = []*os.File{write}
	child.Env = merge(child.Env, []string{"GIT_TRACE2_EVENT=3"})
	return &gitTraceFile{read: read, write: write}, nil
}

func (f *gitTraceFile) close() {
	if f != nil {
		_ = f.read.Close()
		_ = f.write.Close()
	}
}

func (f *gitTraceFile) trace() *gitTrace {
	if f == nil {
		return nil
	}
	_ = f.write.Close()
	return readGitTrace(json.NewDecoder(f.read))
}

type gitTraceError struct{ format, message string }

type gitTrace struct {
	errors []gitTraceError
}

var gitTransferCommands = []string{"fetch", "clone", "ls-remote"}

func readGitTrace(events *json.Decoder) *gitTrace {
	var trace gitTrace
	transferred := false
	servers := map[string]bool{}
	for {
		var event struct{ Event, SID, Name, Fmt, Msg string }
		if events.Decode(&event) != nil {
			break
		}
		switch event.Event {
		case "cmd_name":
			transferred = transferred || slices.Contains(gitTransferCommands, event.Name)
			servers[event.SID] = event.Name == "upload-pack"
		case "error":
			if !servers[event.SID] {
				trace.errors = append(trace.errors, gitTraceError{format: event.Fmt, message: event.Msg})
			}
		}
	}
	if !transferred {
		return nil
	}
	return &trace
}

const (
	accessFormat   = "unable to access '%s': %s"
	rpcFormat      = "RPC failed; %s"
	notFoundFormat = "repository '%s' not found"
	noAuthFormat   = "Authentication failed for '%s'"
)

var (
	tracedAccess = regexp.MustCompile(`^unable to access '.*?': (.*)`)
	tracedCuts   = []string{"early EOF", "the remote end hung up unexpectedly", "protocol error: bad pack header"}
)

// report reads the failure from git's own error records. stderr only tells GitHub's 404 from another origin's:
// git's 404 record is a refusal only when GitHub's words say the repository is not found, as in the stderr
// reading, so after another origin's 404 a review still fetches without its negotiation tip.
func (t *gitTrace) report(stderr string) gitReport {
	var report gitReport
	decided := false
	for _, failure := range t.errors {
		switch {
		case slices.Contains(tracedCuts, failure.format):
			report.cut = true
		case decided:
		case failure.format == accessFormat:
			if access := tracedAccess.FindStringSubmatch(failure.message); access != nil {
				report.cause, report.caused, report.accessed, decided = access[1], true, true, true
			}
		case failure.format == rpcFormat:
			report.cause, report.caused, decided = strings.TrimPrefix(failure.message, "RPC failed; "), true, true
		case failure.format == noAuthFormat:
			report.refused, decided = true, true
		case failure.format == notFoundFormat:
			report.refused, decided = strings.Contains(stderr, gitHubNotFound), true
		}
	}
	return report
}
