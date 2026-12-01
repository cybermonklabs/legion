package fault_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// A broker answer of 408, 429 or 5xx is an outage, and the daemon retries it: each caller of
// these operations keeps the refusal's class from BrokerRefusal (cipher.APIError.Permanent),
// which gives an outage Transient. So each operation that sorts a broker answer gives an outage
// that same class: R1 sorts each error of a boundary into one class, and a later reader of the
// operation's own class (a charge, a record, the boundary_refused notice to the controller) would
// otherwise stop and report as permanent an answer the daemon waits out. The same holds for the
// answers of the repository cache that BucketRead sorts (its health and tar reads, which wait),
// beside BucketPackRead, which already gives an outage Transient
// (dispatch://INFRA-6266/spec#b-r-boundary).
func TestAnOutageAnswerHasOneClassAcrossTheBrokerAndBucketOperations(t *testing.T) {
	t.Parallel()
	outages := []int{408, 429, 500, 502, 503, 504}
	for _, op := range []fault.Op{fault.BrokerEnroll, fault.BrokerRevoke, fault.BrokerRead,
		fault.BrokerRegisterPodSession, fault.BrokerReleasePodSessions} {
		for _, status := range outages {
			want := fault.Broker(fault.BrokerRefusal, status, "", "")
			if got := fault.Broker(op, status, "", ""); got != want {
				t.Errorf("broker %s answered %d: class %v, want %v, the class BrokerRefusal gives the same answer", op, status, got, want)
			}
		}
	}
	for _, status := range outages {
		want := fault.Bucket(fault.BucketPackRead, status)
		if got := fault.Bucket(fault.BucketRead, status); got != want {
			t.Errorf("bucket %s answered %d: class %v, want %v, the class BucketPackRead gives the same answer", fault.BucketRead, status, got, want)
		}
	}
}
