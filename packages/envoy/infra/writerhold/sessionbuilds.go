package writerhold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	claudeEnvoyPlugin = "@sjawhar/claude-envoy"
	codexEnvoyPlugin  = "@sjawhar/codex-envoy"
	// sourceBuild is the version a channel server registers when Claude Code did not load it from
	// its plugin cache.
	sourceBuild = "source"
)

// The channel servers from firstExitingBuild to lastExitingBuild, both included, exit when their
// first dial is refused, and nothing restarts one.
var firstExitingBuild, lastExitingBuild = []int{4, 7, 0}, []int{4, 15, 2}

// sessionBuildsWithin bounds the whole read of envoy_sessions. A heartbeat writes its session's
// entry again past the last one read, so sessions that write faster than the hub answers would
// keep the read from its end.
const sessionBuildsWithin = 5 * time.Minute

// The keys of a recovery's step-1 map that record what its start read of the live sessions.
const (
	step1SessionBuild   = "step1_session_build."
	step1SessionsUnread = "step1_sessions_unread"
)

const sessionStream = kvStreamPrefix + bus.SessionBucket

type sessionBuild struct {
	plugin, version string
	// undecoded is an entry that names no plugin because its value does not decode.
	undecoded bool
}

func (b sessionBuild) String() string { return fmt.Sprintf("%s %q", b.plugin, b.version) }

func (b sessionBuild) channelServer() bool {
	return b.plugin == claudeEnvoyPlugin || b.plugin == codexEnvoyPlugin
}

// exits reports whether a hold ends b's session. A channel server whose version names no release
// counts as one that exits, but for sourceBuild.
func (b sessionBuild) exits() bool {
	if !b.channelServer() || b.version == sourceBuild {
		return false
	}
	major, minor, patch, prerelease, ok := natsversion.Parse(b.version)
	if !ok || prerelease {
		return true
	}
	version := []int{major, minor, patch}
	return slices.Compare(version, firstExitingBuild) >= 0 && slices.Compare(version, lastExitingBuild) <= 0
}

// recoversFromLoss reports whether a hold of w repairs a hub or a store that is lost or damaged:
// its clients are already cut off, and envoy_sessions may be what was lost, so refusing it would
// keep no client working. buckets-recreate also remakes a bucket that is whole, so it is not one.
func recoversFromLoss(w holdrecord.Workflow) bool {
	switch w {
	case holdrecord.WorkflowHubRestore, holdrecord.WorkflowSelectionRecovery, holdrecord.WorkflowBucketsRestore:
		return true
	}
	return false
}

// checkSessionBuilds refuses a hold of w while a live session runs a build that the hold would end,
// and is UNKNOWN when it cannot read every entry of envoy_sessions. It refuses no recovery
// (recoversFromLoss): it writes each such session, and a read that failed, to report, and returns
// them for the hold's step-1 map. Every hold's report lists each session of a source build. A
// measure hold is never set, so it refuses no dial, ends no build and reads none.
func checkSessionBuilds(ctx context.Context, op *Operator, w holdrecord.Workflow, report io.Writer) (map[string]string, error) {
	if w == holdrecord.WorkflowMeasure {
		return nil, nil
	}
	builds, unread := readSessionBuilds(ctx, op, sessionBuildsWithin)
	step1 := map[string]string{}
	var exiting []string
	for _, id := range sortedKeys(builds) {
		switch build := builds[id]; {
		case build.undecoded:
			fmt.Fprintf(report, "%s holds %s, which does not decode and so names no build: no hold is refused for it\n", sessionStream, id)
		case build.exits():
			exiting = append(exiting, fmt.Sprintf("session %s runs %s", id, build))
			step1[step1SessionBuild+id] = build.String()
		case build.channelServer() && build.version == sourceBuild:
			fmt.Fprintf(report, "session %s runs %s, which names no release: no hold is refused for it\n", id, build)
		}
	}
	const why = "a channel server from 4.7.0 to 4.15.2, or of a version that names no release, exits when a hold refuses its first dial, and nothing restarts it"
	if !recoversFromLoss(w) {
		if unread != nil {
			return nil, unknownf(StepPreflight, unread, "the builds of the live sessions")
		}
		if len(exiting) > 0 {
			return nil, refusef(StepPreflight, "%s: %s. The hold row is still released: end or update each session, then run this again", strings.Join(exiting, "; "), why)
		}
		return nil, nil
	}
	if unread != nil {
		step1[step1SessionsUnread] = unread.Error()
		fmt.Fprintf(report, "UNKNOWN %s: the builds of the live sessions: %v. A %s hold starts all the same\n", StepPreflight, unread, w)
	}
	for _, session := range exiting {
		fmt.Fprintf(report, "%s: %s. A %s hold starts all the same\n", session, why, w)
	}
	return step1, nil
}

// readSessionBuilds reads each live entry of envoy_sessions, by its session, until the server
// answers that none follows. It returns what it read before an error beside that error. Each
// request asks for one message, since an account's import can pass only a batch's first reply.
func readSessionBuilds(ctx context.Context, op *Operator, within time.Duration) (map[string]sessionBuild, error) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	builds := map[string]sessionBuild{}
	nc, err := op.Connect(ctx)
	if err != nil {
		return builds, fmt.Errorf("connect to the hub as the operator to read %s: %w", sessionStream, err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return builds, err
	}
	for seq := uint64(1); ; {
		message, err := nextSessionMessage(ctx, js, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return builds, nil
		}
		if err != nil {
			// The server answers nothing to a request the grant refuses: it names the subject in the
			// connection's last error alone.
			if refused := nc.LastError(); refused != nil {
				err = fmt.Errorf("%w (%v)", err, refused)
			}
			return builds, fmt.Errorf("the direct get of %s from sequence %d: %w", sessionStream, seq, err)
		}
		id, ours := strings.CutPrefix(message.Subject, "$KV."+bus.SessionBucket+".")
		if !ours || message.Sequence < seq {
			return builds, fmt.Errorf("the direct get of %s from sequence %d answered %s at sequence %d", sessionStream, seq, message.Subject, message.Sequence)
		}
		seq = message.Sequence + 1
		if id == kvrecords.HoldBarrierKey {
			continue
		}
		switch message.Header.Get("KV-Operation") {
		case "DEL", "PURGE":
			delete(builds, id)
		default:
			builds[id] = decodeSessionBuild(message.Data)
		}
	}
}

func nextSessionMessage(ctx context.Context, js nats.JetStreamContext, seq uint64) (*nats.RawStreamMsg, error) {
	ctx, cancel := context.WithTimeout(ctx, streams.RequestWait)
	defer cancel()
	return js.GetMsg(sessionStream, seq, nats.DirectGetNext("$KV."+bus.SessionBucket+".>"), nats.Context(ctx))
}

// decodeSessionBuild keeps the plugin of an entry whose version is no string, so a channel server
// that writes one is judged as of a version that names no release.
func decodeSessionBuild(value []byte) sessionBuild {
	var entry struct {
		Plugin  string `json:"plugin"`
		Version string `json:"plugin_version"`
	}
	err := json.Unmarshal(value, &entry)
	return sessionBuild{plugin: entry.Plugin, version: entry.Version, undecoded: err != nil && entry.Plugin == ""}
}

func printStep1Sessions(stdout io.Writer, step1 map[string]string) {
	for _, key := range sortedKeys(step1) {
		if id, ok := strings.CutPrefix(key, step1SessionBuild); ok {
			fmt.Fprintf(stdout, "  session %s ran %s when the hold began, and exits when the hold refuses its first dial\n", id, step1[key])
		}
	}
	if unread, ok := step1[step1SessionsUnread]; ok {
		fmt.Fprintf(stdout, "  the builds of the live sessions were not read whole when the hold began: %s\n", unread)
	}
}
