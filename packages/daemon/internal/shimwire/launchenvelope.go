package shimwire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// The launch reporting envelope: the names and descriptors that a reporting generation's
// launcher, role-init, worker shim, slot trampoline, installed wrappers and reaper share.
const (
	// LaunchReportFlag is the private role-init and worker-shim flag that names the inherited
	// descriptor of the generation's launch report endpoint. Only the launcher sets it.
	LaunchReportFlag = "launch-report-fd"
	// LaunchReportVariable names the report endpoint's descriptor in the installed outer wrapper's
	// startup environment.
	LaunchReportVariable = "LEGION_LAUNCH_REPORT_FD"
	// LaunchDataVariable names the read-only launch data descriptor in that environment.
	LaunchDataVariable = "LEGION_LAUNCH_DATA_FD"
	// LaunchedAgentVariable is the marker "<pid>:<start tick>" that the reaper's child carries once
	// its commit is sent.
	LaunchedAgentVariable = "LEGION_LAUNCHED_AGENT"
	// LaunchSelectorVariable and LaunchSessionVariable carry the launcher's verdict on the recorded
	// session ID to the outer wrapper: the selector it inserts and the ID. LaunchGenerationVariable
	// binds both to the generation.
	LaunchSelectorVariable   = "LEGION_LAUNCH_SELECTOR"
	LaunchSessionVariable    = "LEGION_LAUNCH_SESSION_ID"
	LaunchGenerationVariable = "LEGION_LAUNCH_GENERATION"

	// LaunchReportFD and LaunchDataFD are the fixed descriptors of the reporting exec. Neither is a
	// status descriptor.
	LaunchReportFD = 3
	LaunchDataFD   = 4

	// LaunchEntryFlag, LaunchExecFlag, LaunchSelectorFlag, LaunchSessionFlag and LaunchGenerationFlag
	// are the private worker-shim flags of a reporting generation: the agent entry that the trusted
	// vector must start with, the verified outer wrapper that the slot trampoline execs, and the
	// launcher's verdict on the recorded session ID. The selector is SelectorSessionID or
	// SelectorResume, or empty when the vector already holds the matching explicit selector.
	LaunchEntryFlag      = "launch-entry"
	LaunchExecFlag       = "launch-exec"
	LaunchSelectorFlag   = "launch-selector"
	LaunchSessionFlag    = "launch-session-id"
	LaunchGenerationFlag = "launch-generation"
	// LaunchSlotSubcommand and LaunchHelperSubcommand are the hidden worker-shim subcommands: the
	// compiled slot trampoline, and the helper that starts one installed helper program in a child
	// user namespace.
	LaunchSlotSubcommand   = "launch-slot"
	LaunchHelperSubcommand = "launch-helper"
	// LaunchHelperVariable names the verified Legion CLI that the installed wrapper starts its
	// helpers through.
	LaunchHelperVariable = "LEGION_LAUNCH_HELPER"
	// LaunchStartupPath is the image-owned PATH of the startup environment of every holder of the
	// report endpoint.
	LaunchStartupPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

	// RecordedIDVariable and RecordedStartVariable are what the installed agent-start sets before it
	// starts the launcher: the recorded session ID and its selector (SelectorSessionID or
	// SelectorResume).
	RecordedIDVariable    = "AGENT_SESSION_OMP_ID"
	RecordedStartVariable = "AGENT_SESSION_OMP_START"

	SelectorSessionID = "--session-id"
	SelectorResume    = "--resume"
)

// ReservedLaunchNames are the environment names that only the trusted launch chain sets. A
// reporting start removes each of them from caller, role and provider input before it builds any
// environment, and then sets RecordedIDVariable from the launcher's verdict alone. An ordinary
// start removes only the LEGION_LAUNCH* names: the agent reads RecordedIDVariable and the Pod names
// today, so an ordinary start keeps them as the caller gave them.
var ReservedLaunchNames = []string{
	LaunchReportVariable, LaunchDataVariable, LaunchedAgentVariable,
	LaunchSelectorVariable, LaunchSessionVariable, LaunchGenerationVariable, LaunchHelperVariable,
	RecordedIDVariable, RecordedStartVariable,
	"AGENT_SESSION_POD_UID", "AGENT_SESSION_POD_NAME", "AGENT_SESSION_POD_NAMESPACE",
	"AGENT_SESSION_POD_ANNOTATIONS_FILE",
}

// LaunchStartupNames are the only ordinary environment names copied into the startup environment
// of a holder of the report endpoint, beside LaunchStartupPath and the launch names above. Loader
// and interpreter hooks (LD_*, ENV, BASH_ENV, PYTHON*, NODE_OPTIONS, BUN_OPTIONS) are never among
// them; the reaper's child restores the whole ordinary environment from the launch data.
var LaunchStartupNames = []string{"HOME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ", "USER", "LOGNAME"}

// LaunchWrapperNames are the ordinary names that the installed outer wrapper reads before the
// reaper's child restores the launch data. A reporting start copies each one that the application
// environment sets into the wrapper's startup environment, beside LaunchStartupNames.
var LaunchWrapperNames = []string{
	"AGENT_SESSION_ROUTE_DIR", "LEGION_HARNESS_OMP_VERSION", "LEGION_HARNESS_OMP_SHA256", "LEGION_BOOT_TOKEN_FILE",
}

// WithoutReserved returns env without any ReservedLaunchNames entry.
func WithoutReserved(env []string) []string { return WithoutEnv(env, ReservedLaunchNames...) }

// HeldReserved reports the first reserved name that env sets, if any.
func HeldReserved(env []string) (string, bool) {
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(ReservedLaunchNames, name) {
			return name, true
		}
	}
	return "", false
}

// Launch data is the ordinary application environment that the reaper's child restores before its
// final exec. It travels on a read-only descriptor so that no socket holder's startup environment
// carries it. The encoding is launchDataMagic, then one record per entry (a little-endian uint32
// length and that many bytes of NAME=VALUE), then a zero length.
const (
	launchDataMagic = "LGD\x01"
	// MaxLaunchData bounds the encoded launch data.
	MaxLaunchData = 4 << 20
)

// ErrLaunchData reports launch data that is malformed or too large.
var ErrLaunchData = errors.New("invalid launch data")

// EncodeLaunchData frames env. An entry without "=" or with a NUL byte is refused.
func EncodeLaunchData(env []string) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString(launchDataMagic)
	var length [4]byte
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" || strings.ContainsRune(entry, 0) {
			return nil, fmt.Errorf("%w: entry %q", ErrLaunchData, name)
		}
		binary.LittleEndian.PutUint32(length[:], uint32(len(entry)))
		out.Write(length[:])
		out.WriteString(entry)
		if out.Len() > MaxLaunchData {
			return nil, fmt.Errorf("%w: more than %d bytes", ErrLaunchData, MaxLaunchData)
		}
	}
	binary.LittleEndian.PutUint32(length[:], 0)
	out.Write(length[:])
	if out.Len() > MaxLaunchData {
		return nil, fmt.Errorf("%w: more than %d bytes", ErrLaunchData, MaxLaunchData)
	}
	return out.Bytes(), nil
}

// DecodeLaunchData reads framed launch data from r, which may be positioned anywhere: callers use
// an io.SectionReader so that independent reads keep independent offsets.
func DecodeLaunchData(r io.Reader) ([]string, error) {
	limited := io.LimitReader(r, MaxLaunchData+1)
	magic := make([]byte, len(launchDataMagic))
	if _, err := io.ReadFull(limited, magic); err != nil || string(magic) != launchDataMagic {
		return nil, fmt.Errorf("%w: no header", ErrLaunchData)
	}
	read := len(launchDataMagic)
	var env []string
	for {
		var length [4]byte
		if _, err := io.ReadFull(limited, length[:]); err != nil {
			return nil, fmt.Errorf("%w: truncated", ErrLaunchData)
		}
		read += 4
		n := int(binary.LittleEndian.Uint32(length[:]))
		if n == 0 {
			break
		}
		if read+n > MaxLaunchData {
			return nil, fmt.Errorf("%w: more than %d bytes", ErrLaunchData, MaxLaunchData)
		}
		entry := make([]byte, n)
		if _, err := io.ReadFull(limited, entry); err != nil {
			return nil, fmt.Errorf("%w: truncated", ErrLaunchData)
		}
		read += n
		name, _, ok := bytes.Cut(entry, []byte("="))
		if !ok || len(name) == 0 || bytes.IndexByte(entry, 0) >= 0 {
			return nil, fmt.Errorf("%w: malformed entry", ErrLaunchData)
		}
		env = append(env, string(entry))
	}
	var extra [1]byte
	if n, _ := limited.Read(extra[:]); n != 0 {
		return nil, fmt.Errorf("%w: data after the end", ErrLaunchData)
	}
	return env, nil
}
