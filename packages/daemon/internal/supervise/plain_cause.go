package supervise

import (
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// plainCause is the sentence the daemon tells a death by where the runtime read its cause
// (runtime.DeathCause), and "" for every other death. It is the daemon's own words, with numbers
// it formats from the quantities the runtime parsed (plainSize), and it names what the role's own
// work can change: the memory limit of a `roles` container the kernel killed for memory; the
// resource, the use and the request of the container a node-pressure eviction named over its
// memory or ephemeral-storage request, since that pod passed its request and not its limit; and
// the disk limit of an eviction for the pod's own disk (dispatch://INFRA-1117 R9). It reads after
// "because", as every cause a let-go records does (EndedWork.Cause), and it leads the death's
// cause wherever that is told: the claim's record of it, which the notices of a claim its deaths
// fail carry (deathCause), and the record of what the death ended, which the role's next task
// carries (endDied). The container a node-pressure eviction named is one the pod's spec holds,
// which the runtime checked, so no word of the kubelet's message reaches the sentence. Ephemeral
// storage over its request is told as the container's own disk, outside $TMPDIR, since that is
// the whole of what the kubelet counts as the container's there: $TMPDIR is on the issue's
// volume, which it does not count. What either disk eviction asks of the role — what the
// kubelet counted, the pod's test database among it where the pod kept that on a counted volume,
// and where large files go — is no part of the sentence: the notes that tell the record state the
// death's kind, that count, and R9's large-files step as fields (EndedWork.Death,
// TestDatabaseCounted, diskLargeFiles), and the role's prompt says what each asks
// (dispatch://INFRA-1117 R9, R11). The notices of a failed claim carry the sentence alone, since
// their reader is not the role.
//
// The memory limit's sentence is the one statement the role's next task makes that its pod ran
// out of memory: it says what the out-of-memory note's reason says, that the container that runs
// every role of the issue was killed, and names the limit, so the note behind it names no reason
// and keeps only its guidance (OutOfMemoryNote, which reads the record's EndedWork.Death).
func plainCause(cause runtime.DeathCause) string {
	switch cause.Kind {
	case runtime.DeathMemoryLimit:
		return plainKilled + plainSize(cause.Limit) + " memory limit"
	case runtime.DeathMemoryRequest:
		return plainEvicted + "for node memory pressure because its " + cause.Container + " container was using " +
			plainSize(cause.Use) + ", more than its " + plainSize(cause.Request) + " memory request"
	case runtime.DeathDiskRequest:
		return plainEvicted + "for node disk pressure because its " + cause.Container + " container was using " +
			plainSize(cause.Use) + " of its own disk, outside $TMPDIR, more than its " + plainSize(cause.Request) + " ephemeral storage request"
	case runtime.DeathDiskLimit:
		return plainEvicted + "because its container's own disk, outside $TMPDIR, passed its " + plainSize(cause.Limit) + " limit"
	}
	return ""
}

// diskLargeFiles is R9's kept step (texts.LargeFilesUnderTmpdir) for either disk eviction
// (runtime.DeathDiskLimit or runtime.DeathDiskRequest), and "" for every other death
// (dispatch://INFRA-1117 R9, kept as a field by dispatch://INFRA-3686 R8).
func diskLargeFiles(kind runtime.DeathCauseKind) string {
	if kind == runtime.DeathDiskLimit || kind == runtime.DeathDiskRequest {
		return texts.LargeFilesUnderTmpdir
	}
	return ""
}

// The two openings every sentence of plainCause starts with: the kernel's kill of the `roles`
// container for memory, and the kubelet's eviction of the pod.
const (
	plainKilled  = "the pod's roles container, which runs every role of this issue, was killed because it used more than its "
	plainEvicted = "the kubelet evicted the pod "
)

// runtimeDetail introduces the runtime's own account of a death behind the plain sentence of its
// cause (deathCause, endDied), so a reader tells the daemon's words from the runtime's.
const runtimeDetail = "The runtime's detail: "

// plainSize is a number of bytes as a person reads one: in GiB from one GiB up and in MiB from one
// MiB up, rounded to two decimals with the zeros that end them dropped (8 GiB, 15.34 GiB, 768 MiB),
// and in bytes below a MiB. Two decimals write a use more than 0.005 of its unit over a request as
// more than it, where one decimal would write 8.04 GiB as 8 GiB; a use less than 0.005 of its unit
// over a request still reads as equal to it (8 GiB and 1 MiB is written 8 GiB).
func plainSize(bytes int64) string {
	const mib, gib = 1 << 20, 1 << 30
	amount := func(value float64) string {
		return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(value, 'f', 2, 64), "0"), ".")
	}
	switch {
	case bytes >= gib:
		return amount(float64(bytes)/gib) + " GiB"
	case bytes >= mib:
		return amount(float64(bytes)/mib) + " MiB"
	}
	return strconv.FormatInt(bytes, 10) + " bytes"
}
