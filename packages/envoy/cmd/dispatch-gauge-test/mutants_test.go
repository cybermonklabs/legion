package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkoutWith writes source as the gauge's cloudsql.go of a checkout and returns its root.
func checkoutWith(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, gaugeSource)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// everySite is a source holding each wrong decoder's substitution sites once.
func everySite() string {
	var source strings.Builder
	for _, decoder := range wrongDecoders {
		for _, s := range decoder.substitutions {
			source.WriteString(s.old + "\n")
		}
	}
	return source.String()
}

// TestEachWrongDecoderIsOneCheckedSubstitution: each wrong decoder's source differs from the
// gauge's by its own substitutions alone, and identities.json names its overlay, the test that
// must fail on it and that failure's phrase.
func TestEachWrongDecoderIsOneCheckedSubstitution(t *testing.T) {
	t.Parallel()
	original := everySite()
	root := checkoutWith(t, original)
	output := t.TempDir()
	if err := writeMutants(root, output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(output, "identities.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identities struct {
		Mutants map[string]mutantIdentity `json:"mutants"`
	}
	if err := json.Unmarshal(data, &identities); err != nil {
		t.Fatal(err)
	}
	if len(identities.Mutants) != 6 {
		t.Fatalf("identities.json names %d wrong decoders, want 6", len(identities.Mutants))
	}
	for _, decoder := range wrongDecoders {
		identity := identities.Mutants[decoder.name]
		if identity.Test != decoder.test || identity.Phrase != decoder.phrase || identity.Phrase == "" {
			t.Errorf("%s: identity %+v, want test %s and phrase %q", decoder.name, identity, decoder.test, decoder.phrase)
		}
		changed, err := os.ReadFile(filepath.Join(output, decoder.name, "cloudsql.go"))
		if err != nil {
			t.Fatal(err)
		}
		want := original
		for _, s := range decoder.substitutions {
			want = strings.Replace(want, s.old, s.new, 1)
		}
		if string(changed) != want || string(changed) == original {
			t.Errorf("%s: the wrong decoder's source is not the gauge's with its own substitutions", decoder.name)
		}
		overlay, err := os.ReadFile(identity.Overlay)
		if err != nil || !strings.Contains(string(overlay), filepath.Join(output, decoder.name, "cloudsql.go")) {
			t.Errorf("%s: overlay %s = %s, %v, want it to replace the gauge's source by the wrong decoder's", decoder.name, identity.Overlay, overlay, err)
		}
	}
}

// TestAWrongDecoderWhoseSiteIsGoneIsRefused: a source missing a site, or holding it twice, writes
// no wrong decoder, since its substitution would no longer be the one the check names.
func TestAWrongDecoderWhoseSiteIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	site := wrongDecoders[0].substitutions[0].old
	for name, source := range map[string]string{
		"missing": strings.Replace(everySite(), site, "", 1),
		"twice":   everySite() + site + "\n",
	} {
		output := filepath.Join(t.TempDir(), "mutants")
		err := writeMutants(checkoutWith(t, source), output)
		if err == nil || !strings.Contains(err.Error(), wrongDecoders[0].name) {
			t.Errorf("%s site: writeMutants = %v, want a refusal naming %s", name, err, wrongDecoders[0].name)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Errorf("%s site: the refused run made %s (%v)", name, output, err)
		}
	}
}
