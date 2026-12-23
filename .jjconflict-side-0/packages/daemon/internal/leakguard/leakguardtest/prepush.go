package leakguardtest

// PrepushFixtureName selects the kit-specific settings in the shared Legion fixture executable.
const PrepushFixtureName = "legion-prepush-fixture"

// PrepushFixture names the kit's trust list, its test deadline, and the span of each wait under
// that deadline as a time.ParseDuration text (programbound.SetPrepushFixtureDeadline); Deadline and
// Span are set together or not at all. The other paths are under the same directory as the symlink
// that starts the executable. Only the fixture build reads it.
type PrepushFixture struct {
	TrustedList string
	Deadline    string
	Span        string
}
