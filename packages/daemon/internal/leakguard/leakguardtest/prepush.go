package leakguardtest

// PrepushFixtureName selects the kit-specific settings in the shared Legion fixture executable.
const PrepushFixtureName = "legion-prepush-fixture"

// PrepushFixture names the kit's trust list and test deadline. The other paths are under the
// same directory as the symlink that starts the executable. Only the fixture build reads it.
type PrepushFixture struct {
	TrustedList string
	Deadline    string
}
