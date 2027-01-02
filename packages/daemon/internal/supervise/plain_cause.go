package supervise

import (
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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

const (
	plainKilled  = "the pod's roles container, which runs every role of this issue, was killed because it used more than its "
	plainEvicted = "the kubelet evicted the pod "
)

const diskTask = "Keep large files under $TMPDIR, on the issue's volume."

const diskLimitCounts = "That limit counts the container's logs, what is written in the container's own layer and each role's ~/.config, " +
	"and a role's home layer, /tmp and /var/tmp only in a pod whose worker image predates their move to the issue's volume."

const testDatabaseCounts = "It also counts the pod's test database, which fills up with the databases test runs make and never drop. " +
	"Drop each database a test run makes when the run ends."

func diskLimitTask(cause runtime.DeathCause) string {
	if cause.TestDatabaseCounted {
		return diskLimitCounts + " " + testDatabaseCounts + " " + diskTask
	}
	return diskLimitCounts + " " + diskTask
}

func diskNote(cause runtime.DeathCause) string {
	switch cause.Kind {
	case runtime.DeathDiskLimit:
		return diskLimitTask(cause)
	case runtime.DeathDiskRequest:
		return diskTask
	}
	return ""
}

const runtimeDetail = "The runtime's detail: "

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
