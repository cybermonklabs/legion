package tsbridge

// The unexported names of the package that its external tests use: they are in package
// tsbridge_test, since internal/testrepo, which they use, imports internal/transform, which
// imports this package.
var (
	Launch   = launch
	Embedded = embedded
)

// Dir is the bridge's temporary directory.
func (b *Bridge) Dir() string { return b.dir }

// Stop stops the bridge.
func (b *Bridge) Stop() error { return b.stop() }
