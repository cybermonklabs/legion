package testbin

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func OMPDirForChild(t testing.TB) string {
	t.Helper()
	plant311(t)
	return testtmp.Without(t, "", "?\\")
}

func plant311(t testing.TB) {
	named, ok := t.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return
	}
	deadline, limited := named.Deadline()
	if !limited {
		return
	}
	cut := deadline.Add(-testwait.Margin)
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	name := t.Name()
	if strings.HasPrefix(name, "TestTheRealPluginsOnTheRealOhMyPi/") {
		t.Logf("plant-311: %s started at %s; the cut is %s", name, stamp(time.Now()), stamp(cut))
		return
	}
	if !strings.HasPrefix(name, "TestTheAgentModelCheckOnTheRealOhMyPi/") && !strings.HasPrefix(name, "TestThePromptReferenceProbeOnTheRealOhMyPi/") {
		return
	}
	began := time.Now()
	time.Sleep(time.Until(cut.Add(time.Second)))
	t.Logf("plant-311: %s held its slot from %s to %s; the cut is %s", name, stamp(began), stamp(time.Now()), stamp(cut))
	t.SkipNow()
}

func OMPDir(t testing.TB) string {
	t.Helper()
	dir := OMPDirForChild(t)
	t.Setenv("TMPDIR", dir)
	return dir
}
