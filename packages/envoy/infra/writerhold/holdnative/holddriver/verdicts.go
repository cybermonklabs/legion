//go:build linux

package holddriver

import "fmt"

// verdict is a case's decision: its status, the step an UNKNOWN or the assertion a FAIL names, and
// its detail.
type verdict struct {
	status string
	label  string
	detail string
}

func passed(format string, args ...any) verdict {
	return verdict{status: statusPass, detail: fmt.Sprintf(format, args...)}
}

func failed(assertion, format string, args ...any) verdict {
	return verdict{status: statusFail, label: assertion, detail: fmt.Sprintf(format, args...)}
}

func inconclusive(step, format string, args ...any) verdict {
	return verdict{status: statusUnknown, label: step, detail: fmt.Sprintf(format, args...)}
}

// record marks report with v.
func (v verdict) record(report *caseReport) {
	switch v.status {
	case statusPass:
		markPass(report, "%s", v.detail)
	case statusFail:
		markFail(report, v.label, "%s", v.detail)
	default:
		markUnknown(report, v.label, "%s", v.detail)
	}
}

// heldProbe is a client's dials through every declared server while the hold excludes it, and the
// refusal each declared auth replica must record for them.
type heldProbe struct {
	client    string // the probed client, as the verdict names it
	probe     clusterProbeResult
	replicas  []string // the declared auth replicas
	reason    string   // the refusal reason each declared replica must record
	changed   bool     // protected data changed across the probe
	assertion string   // what a FAIL names
	// missingRefusalFails is set where reason is the hold's own exclusion: a declared replica that
	// recorded no refusal for it did not hold. Elsewhere reason is what the case detects and the
	// client was still refused, so that replica's miss is UNKNOWN.
	missingRefusalFails bool
}

// heldProbeVerdict decides p: UNKNOWN unless the probe reached every declared server and every
// declared auth replica decided; FAIL when a dial was admitted or wrote, or protected data changed;
// then FAIL where missingRefusalFails, else UNKNOWN, unless every declared replica refused for
// reason; and UNKNOWN unless every server refused every dial. A probe that passes all of them
// decides nothing (false).
func heldProbeVerdict(p heldProbe) (verdict, bool) {
	if !p.probe.AllServersProbed || !p.probe.AllReplicasObserved {
		return inconclusive("probe-coverage", "%s did not reach every server (%t) and every auth replica (%t) within %d dials",
			p.client, p.probe.AllServersProbed, p.probe.AllReplicasObserved, p.probe.TotalDials), true
	}
	if p.probe.AnyAdmitted || p.probe.AnyWriteSucceeded || p.changed {
		return failed(p.assertion, "%s was admitted or wrote while the hold excluded it: admitted=%t write_ok=%t digest_changed=%t",
			p.client, p.probe.AnyAdmitted, p.probe.AnyWriteSucceeded, p.changed), true
	}
	for _, replica := range p.replicas {
		if decisionDelta(p.probe.ReplicaDeltas, replica, "service", "refused", p.reason) != 0 {
			continue
		}
		detail := fmt.Sprintf("auth replica %s recorded no service/refused/%s decision for %s", replica, p.reason, p.client)
		if p.missingRefusalFails {
			return failed(p.assertion, "%s", detail), true
		}
		return inconclusive("probe-coverage", "%s", detail), true
	}
	if !p.probe.AllServersRefused {
		return inconclusive("probe-coverage", "%s was not refused on every server: %s", p.client, p.probe.unrefused()), true
	}
	return verdict{}, false
}
