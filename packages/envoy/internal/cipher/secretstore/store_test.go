package secretstore_test

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

func TestNotFoundPrintsTheClientsFailure(t *testing.T) {
	worded := errors.New("DescribeSecret: the store holds no such secret")
	err := secretstore.NotFound(worded)
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("NotFound(%v) does not match ErrNotFound", worded)
	}
	if !errors.Is(err, worded) {
		t.Errorf("NotFound(%v) does not unwrap to the client's failure", worded)
	}
	if err.Error() != worded.Error() {
		t.Errorf("NotFound prints %q, want the client's %q", err, worded)
	}
}
