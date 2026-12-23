package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/logtest"
)

// valueDigest names a value by its length and the first sixteen hex digits of its SHA-256, which
// keeps diagnostic output useful without printing the value itself.
func valueDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%d bytes, sha256 %x", len(value), sum[:8])
}

// grantAndRelease puts secret into the fixture's store, asks the fixture's session for name and
// releases the grant, answering the value the release handed over. Every secret the rows below
// build is the operator's own and agent tier, so Create grants it at once and the release needs
// no approval.
func grantAndRelease(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey, secret memory.Secret, name string) string {
	t.Helper()
	retag(t, m, secret)
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "read "+name, name), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = state %q, grant %v, %v; want an automatic grant", name, request.State, request.GrantID, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values(%s): %v", name, err)
	}
	value, released := release.Values[name]
	if !released {
		t.Fatalf("Values released %d names, none of them %s", len(release.Values), name)
	}
	return value
}

// trimLines are the lines capture holds of TrailingLineEndingRemovedMessage, in the order the
// broker wrote them, each as its level and its attributes by key (loggedLines, which fails t on a
// line that carries one key twice).
func trimLines(t *testing.T, capture *logtest.Recorder) []loggedLine {
	t.Helper()
	return loggedLines(t, capture, TrailingLineEndingRemovedMessage)
}

// trimLinesNaming counts those lines whose name attribute is secret.
func trimLinesNaming(t *testing.T, capture *logtest.Recorder, secret string) int {
	t.Helper()
	count := 0
	for _, line := range trimLines(t, capture) {
		if line.attrs["name"] == secret {
			count++
		}
	}
	return count
}

// wantTrimLog holds a capture to one line for each secret whose value the shape rule changed and
// to none for each it left alone: the line is at INFO, carries TrailingLineEndingRemovedMessage
// and the one attribute name holding the secret's name, and nothing else — no grant, no
// enrollment and no part of any value — which the line's message (trimLines reads only that
// message's lines), its level and its one attribute, name, pin.
func wantTrimLog(t *testing.T, capture *logtest.Recorder, changed, unchanged []string) {
	t.Helper()
	lines := trimLines(t, capture)
	for _, secret := range changed {
		got := 0
		for _, line := range lines {
			if len(line.attrs) == 1 && line.level == slog.LevelInfo && line.attrs["name"] == secret {
				got++
			}
		}
		if got != 1 {
			t.Errorf("the log holds %d INFO lines %q naming %s and nothing else, want exactly one; its lines of the shape rule are: %s",
				got, TrailingLineEndingRemovedMessage, secret, fmt.Sprint(lines))
		}
	}
	for _, secret := range unchanged {
		if got := trimLinesNaming(t, capture, secret); got != 0 {
			t.Errorf("the log holds %d lines of the shape rule naming %s, want none: the rule changed no value of it", got, secret)
		}
	}
	if len(lines) != len(changed) {
		t.Errorf("the log holds %d lines of the shape rule, want one for each changed value (%d): %s",
			len(lines), len(changed), fmt.Sprint(lines))
	}
}

// A release trims a stored one-line value, preserves a multiline value, and passes
// the normalized input to the minter without touching the minted result.
func TestTheBrokerTrimsAStoredValuesTrailingLineEnding(t *testing.T) {
	t.Parallel()
	const pem = "-----BEGIN KEY-----\nabc\n-----END KEY-----\n"
	m, enrollmentID, key, _ := newAppFixture(t, "MINTED_INPUT_KEY")
	capture := captureRecords(m)

	for _, c := range []struct{ row, secret, stored, want string }{
		{"one-line-token", "LINE_FEED_KEY", "tok\r\n\n", "tok"},
		{"multiline-document", "PEM_DOCUMENT_KEY", pem, pem},
	} {
		t.Run(c.row, func(t *testing.T) {
			released := grantAndRelease(t, m, enrollmentID, key,
				policytest.Secret(c.secret, fixtureOperator, policy.TierAgent, c.stored), c.secret)
			if released != c.want {
				t.Fatalf("%s released %s, want %s", c.secret, valueDigest(released), valueDigest(c.want))
			}
		})
	}

	t.Run("a-minted-types-input", func(t *testing.T) {
		// The input is a value the github-app decoder reads, which the policy serves; the stored
		// value is that with a line ending, which the rule removes before the minter sees it.
		const secret, token = "MINTED_INPUT_KEY", "minted-token\n"
		input := policytest.TypeValue(policy.TypeGitHubApp)
		stored := input + "\n"
		given := ""
		m.Minters = map[string]TypeMinter{
			policy.TypeGitHubApp: {Mint: func(_ context.Context, request secrets.MintRequest) (secrets.Minted, error) {
				given = request.Value
				return secrets.Minted{Value: token}, nil
			}},
		}
		released := grantAndRelease(t, m, enrollmentID, key,
			policytest.TypeSecret(secret, fixtureOperator, policy.TierAgent, policy.TypeGitHubApp, stored), secret)
		if given != input {
			t.Errorf("the minter was given %s, want the stored value with its trailing line ending removed, %s", valueDigest(given), valueDigest(input))
		}
		if released != token {
			t.Errorf("the minted token was released as %s, want the minter's own answer, %s", valueDigest(released), valueDigest(token))
		}
	})

	wantTrimLog(t, capture, []string{"LINE_FEED_KEY", "MINTED_INPUT_KEY"}, []string{"PEM_DOCUMENT_KEY"})
}
