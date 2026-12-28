package enroll_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	enroll.RequestsPendingEnder = requests.PendingEnder{}
	os.Exit(testwait.Run(m))
}

func TestAnEnrollmentServiceWithNoPendingEnderIsNotBuilt(t *testing.T) {
	if svc, err := enroll.New(&enroll.Service{}, nil); err == nil || svc != nil {
		t.Fatalf("enroll.New with no PendingEnder = %v, %v; want no service and an error", svc, err)
	}
}
