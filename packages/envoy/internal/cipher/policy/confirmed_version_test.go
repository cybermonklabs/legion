package policy

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/metrics"
)

const confirmationSource = "projects/123/secrets/example-version"

type confirmationStore struct{ secretstore.Store }

func (confirmationStore) ReadVersion(_ context.Context, source, version string, _ secretstore.ReadOptions) (string, string, error) {
	return `{"type":"authorized_user","client_id":"client","client_secret":"fixture","refresh_token":"fixture"}`, source + "/versions/" + version, nil
}

func TestConfirmedVersionUsesOnlyTheLiveSource(t *testing.T) {
	t.Parallel()
	const name = "VERSION_KEY"
	currentSource := TypeSource(TypeGoogleLogin, confirmationSource)
	key := valueKey{version: "1", secretType: TypeGoogleLogin}
	c := Current{
		loader: Loader{StoreReads: NewStoreReads(metrics.New())},
		mu:     make(chan struct{}, 1), values: map[string]*valueState{name: {listed: key, decoded: key}},
	}
	set := NewSet(map[string]Secret{name: {Name: name, Source: currentSource}})
	set.in = inputsOf(Loader{Store: confirmationStore{}})
	c.inputs.Store(set.in)
	set.versions = map[string]string{name: "1"}
	c.set.Store(set)
	for _, row := range []struct {
		name, source, version, want string
		from                        *inputs
	}{
		{name: "current source", source: currentSource, want: confirmationSource + "/versions/1"},
		{name: "old source at the same version", source: TypeSource(TypeGoogleLogin, "projects/123/secrets/example-old")},
		{name: "read by earlier inputs", source: currentSource, version: "earlier readback",
			want: confirmationSource + "/versions/1", from: inputsOf(Loader{Store: confirmationStore{}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			lk := Lookup{Secret: Secret{Name: name, Source: row.source}, Served: true, version: "1",
				readVersion: row.version, readInputs: row.from}
			version, err := c.ConfirmedVersion(t.Context(), name, lk, func(*Set, []string) (bool, error) { return true, nil })
			if err != nil || version != row.want {
				t.Errorf("confirmation = %q, %v; want %q", version, err, row.want)
			}
		})
	}
}

func TestRereadReusesOnlyTheMatchingValidationRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, source, version, want string }{
		{"matching read", confirmationSource, "1", confirmationSource + "/versions/1"},
		{"different version", confirmationSource, "2", ""},
		{"different source", "projects/123/secrets/example-other", "1", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			const name = "VERSION_KEY"
			in := inputsOf(Loader{Store: confirmationStore{}})
			read := valueRead{name: name, in: in, source: row.source, key: valueKey{version: row.version, secretType: TypeGoogleLogin}}
			c := Current{
				loader: Loader{StoreReads: NewStoreReads(metrics.New())},
				mu:     make(chan struct{}, 1), values: map[string]*valueState{name: {listed: read.key}},
			}
			c.inputs.Store(in)
			lk := Lookup{Secret: Secret{Name: name, Source: TypeSource(TypeGoogleLogin, confirmationSource)}, Served: true, version: "1"}
			if err := c.readValues(t.Context(), func() error { return c.lock(t.Context()) }, []valueRead{read}, false, &lk, readCause{reread: name}); err != nil {
				t.Fatal(err)
			}
			if c.values[name].decoded != read.key || c.values[name].refused {
				t.Fatalf("the fixture did not validate %q at version %q", row.source, row.version)
			}
			if lk.readVersion != row.want {
				t.Errorf("reusable version = %q; want %q", lk.readVersion, row.want)
			}
		})
	}
}
