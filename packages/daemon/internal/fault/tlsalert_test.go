package fault_test

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

func TestATLSAlertIsFoundAnywhereInTheErrorTree(t *testing.T) {
	t.Parallel()
	dial := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	remote := &net.OpError{Op: "remote error", Err: errors.New("certificate required")}
	local := &net.OpError{Op: "local error", Err: errors.New("unexpected message")}
	for _, row := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{dial, false},
		{errors.New(remote.Error()), false},
		{fmt.Errorf("handshake: %w", remote), true},
		{local, true},
		{tls.AlertError(40), true},
		{errors.Join(dial, fmt.Errorf("handshake: %w", remote)), true},
	} {
		if got := fault.TLSAlert(row.err); got != row.want {
			t.Errorf("TLSAlert(%v) = %t, want %t", row.err, got, row.want)
		}
	}
}
