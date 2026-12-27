package holdnative

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/infra/writerhold"
)

// Broker is an owned broker replica and the loopback HTTP port it actually serves.
// The driver reads that port from its startup log before constructing Brokers.
type Broker struct {
	Process *Process
	Port    int
}

// Brokers is the driver's explicit selection of real local broker replicas.
// Cluster, Namespace and Deployment are selection labels for the existing command
// flags, not Kubernetes resources. No Kubernetes object is constructed or read.
type Brokers struct {
	Cluster, Namespace, Deployment string
	Replicas                       []Broker
}

// Read is suitable for NewDeps's servingBroker argument. It reads each live
// replica's /proc executable bytes and owned HTTP listener. A stopped replica is
// omitted, like a non-running pod; an unreadable live one makes the reading UNKNOWN.
// BrokerReading.Pods holds actual PID/starttime/generation identities, not pod names.
func (b Brokers) Read(ctx context.Context, sel writerhold.BrokerSelection) (writerhold.BrokerReading, error) {
	unknown := func(err error, what string) (writerhold.BrokerReading, error) {
		return writerhold.BrokerReading{}, &writerhold.Unknown{Step: writerhold.StepPreflight, What: what, Err: err}
	}
	if b.Cluster == "" || b.Namespace == "" || b.Deployment == "" ||
		sel.Cluster != b.Cluster || sel.Namespace != b.Namespace || sel.Deployment != b.Deployment {
		return unknown(nil, "the selected serving broker is not this run's declared local broker group")
	}
	reading := writerhold.BrokerReading{Selection: sel}
	var run *Run
	seen := map[*Process]bool{}
	var mismatches []string
	for _, replica := range b.Replicas {
		p := replica.Process
		if p == nil || seen[p] || (run != nil && p.run != run) {
			return unknown(nil, "the local broker group has a missing, duplicate or foreign owned process")
		}
		run, seen[p] = p.run, true
		g := p.current()
		if g == nil || finished(g) {
			continue
		}
		facts, err := inspect(ctx, g)
		if err != nil {
			return unknown(err, "read the selected live broker's process and executable digest")
		}
		if facts.Executable != p.command.Path {
			return unknown(nil, "the selected broker child no longer executes its declared broker binary")
		}
		if err := listening(ctx, g, replica.Port); err != nil {
			return unknown(err, "establish the selected live broker's own loopback HTTP listener")
		}
		if len(reading.Pods) == 0 {
			reading.Selection.Digest = facts.Digest
		}
		reading.Pods = append(reading.Pods, facts.Identity.String())
		if facts.Digest != sel.Digest {
			mismatches = append(mismatches, fmt.Sprintf("%s runs %s", facts.Identity, facts.Digest))
		}
	}
	if len(mismatches) > 0 {
		return writerhold.BrokerReading{}, &writerhold.Refusal{Step: writerhold.StepPreflight,
			What: fmt.Sprintf("the selected local serving broker runs another build than the checked %s: %s", sel.Digest, strings.Join(mismatches, "; "))}
	}
	if len(reading.Pods) == 0 {
		return unknown(errors.New("no declared local broker process is serving"), "read the selected local serving broker")
	}
	return reading, nil
}
