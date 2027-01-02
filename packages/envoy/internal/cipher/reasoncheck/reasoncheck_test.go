package reasoncheck

import (
	"errors"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

// pieces are the runs of eight or more letters and digits in secret, or secret whole where it has
// none: a text that holds none of them holds no part of the secret a reader could tell.
func pieces(secret string) []string {
	var found []string
	for _, run := range strings.FieldsFunc(secret, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(run) >= 8 {
			found = append(found, run)
		}
	}
	if len(found) == 0 {
		return []string{secret}
	}
	return found
}

// TestAReasonHoldingACredentialIsRefusedWithTheFixedMessage: each made-up credential of a form
// credentialform names (credentialformtest.Planteds) and each the detector must find
// (credentialstest.Shapes), as a reason beside words that are none of it, is ErrSuspectedCredential,
// whose text is the same for every one and holds no piece of the credential.
func TestAReasonHoldingACredentialIsRefusedWithTheFixedMessage(t *testing.T) {
	t.Parallel()
	type planted struct{ name, reason, secret string }
	var rows []planted
	for _, p := range credentialformtest.Planteds(t) {
		rows = append(rows, planted{p.Name, "rotate " + p.Text + " for staging", p.Text})
	}
	for _, shape := range credentialstest.Shapes() {
		rows = append(rows, planted{shape.Name, "rotate it: " + shape.Text, strings.Join(shape.Secrets, " ")})
	}
	for _, row := range rows {
		err := Check(row.reason)
		if !errors.Is(err, ErrSuspectedCredential) {
			t.Errorf("Check(a reason holding %s) = %v; want ErrSuspectedCredential", row.name, err)
			continue
		}
		if err.Error() != ErrSuspectedCredential.Error() {
			t.Errorf("Check(a reason holding %s) says %q; want the fixed %q", row.name, err, ErrSuspectedCredential)
		}
		for _, piece := range pieces(row.secret) {
			if strings.Contains(err.Error(), piece) {
				t.Errorf("Check(a reason holding %s) says %q, which holds %q of it", row.name, err, piece)
			}
		}
	}
}

// TestAReadableReasonPasses: a reason that names a credential without holding one, links to an
// issue or a pull request, and each text the detector must leave as written
// (credentialstest.Readable) passes, and so does an empty reason, which a machine login signs.
func TestAReadableReasonPasses(t *testing.T) {
	t.Parallel()
	reasons := []string{
		"",
		"rotate the API key for staging",
		"the token expired, need read access",
		"rotate the GitHub token for staging",
		"connect to the staging database with its password",
		"see https://github.com/cybermonklabs/legion/pull/22896 and dispatch://INFRA-7964",
		"INFRA-7964: read the grant log of dispatch.theorem.dev",
	}
	for _, reason := range append(reasons, credentialstest.Readable()...) {
		if err := Check(reason); err != nil {
			t.Errorf("Check(%q) = %v; want nil: it holds no credential", reason, err)
		}
	}
}

// TestAHarmlessExampleTheDetectorFlagsIsRefusedAndItsRewordingPasses: Check keeps the shared
// detector as it is, so a reason that holds no credential but a shape the detector takes for one
// is refused, and the session rewords it. A curl example whose -b names a cookie file is refused
// (the detector reads the value of curl's -b as a cookie whatever it is), and the same example
// without -b passes. An approval cited as an Authorization header is refused (the detector reads
// the value after Authorization: as the header's credential), and the same ask cited in prose
// passes. The ask is made up.
func TestAHarmlessExampleTheDetectorFlagsIsRefusedAndItsRewordingPasses(t *testing.T) {
	t.Parallel()
	const ask = "dispatch://INFRA-1234/ask/3f2b9c4e-7a1d-4e8b-9c6f-2d5a8b1e4c70"
	for _, row := range []struct{ refused, reworded string }{
		{"check the status page with curl -b cookies.txt https://app.example/api", "check the status page with curl https://app.example/api"},
		{"deploy the staging service; Authorization: " + ask, "deploy the staging service; the person approved this in " + ask},
	} {
		if err := Check(row.refused); !errors.Is(err, ErrSuspectedCredential) {
			t.Errorf("Check(%q) = %v; want ErrSuspectedCredential: the detector takes a shape in it for a credential", row.refused, err)
		}
		if err := Check(row.reworded); err != nil {
			t.Errorf("Check(%q) = %v; want nil: it holds no credential and no shape the detector takes for one", row.reworded, err)
		}
	}
}
