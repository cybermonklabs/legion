package boot_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

// The two refusals an operator greps for, as the broker worded them before the identity code
// moved into the providers. They are compared byte for byte, not by substring: a sentence that
// still holds the words but reads differently is a changed operator interface, which an upgrade
// must not bring (spec R5). A build that leaves a provider out reads a shorter account form, so
// the first is pinned for the build this test runs in, every registered provider's form.
const (
	accountFormRefusal = "config: an account is system:serviceaccount:<namespace>:<name> or google:<service account email>"
	podAccountRefusal  = `BROKER_POD_OPERATORS must name system:serviceaccount:<namespace>:<name> accounts, got "not-an-account=ada@example.com"`
)

// TestTheAccountRefusalsReadAsTheyDid: the account-form refusal and the pod-account refusal are
// the sentences today's broker gives, exactly, and each still carries the sentinel its callers
// classify it by (errors.Is). The text is the operator's interface and the sentinel is the
// code's; a change to either is a break, and the two are tested together because a fix to one
// can quietly undo the other.
func TestTheAccountRefusalsReadAsTheyDid(t *testing.T) {
	err := boot.AccountFormError()
	if got := err.Error(); got != accountFormRefusal {
		t.Errorf("the account-form refusal reads\n  %q\nwant\n  %q", got, accountFormRefusal)
	}
	if !errors.Is(err, identity.ErrAccountForm) {
		t.Errorf("the account-form refusal does not carry identity.ErrAccountForm, which config matches it by")
	}
	// The same refusal as a setting's reader gives it: config.ParseAccount answers the registry's
	// error unchanged, so an operator reading BROKER_API_ACCOUNTS sees that one sentence.
	_, parsed := config.ParseAccount("BROKER_API_ACCOUNTS", "listener=arn:aws:iam::111122223333:role/example", "arn:aws:iam::111122223333:role/example")
	if parsed == nil || parsed.Error() != accountFormRefusal {
		t.Errorf("config.ParseAccount(an account of no form) = %v, want exactly %q", parsed, accountFormRefusal)
	}

	_, pod := boot.ParsePodAccount("BROKER_POD_OPERATORS", "not-an-account=ada@example.com", "not-an-account")
	if pod == nil || pod.Error() != podAccountRefusal {
		t.Errorf("the pod-account refusal reads\n  %v\nwant\n  %q", pod, podAccountRefusal)
	}
	if pod != nil && !errors.Is(pod, identity.ErrAccountForm) {
		t.Errorf("the pod-account refusal does not carry identity.ErrAccountForm")
	}
	// A sentinel that prints inside the sentence is the way this breaks: the wrap must classify
	// the error without adding a word to what an operator reads.
	if pod != nil && strings.Contains(pod.Error(), identity.ErrAccountForm.Error()) {
		t.Errorf("the pod-account refusal prints the sentinel inside its own sentence: %q", pod)
	}
}
