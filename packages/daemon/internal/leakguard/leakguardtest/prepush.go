package leakguardtest

// PrepushFixtureName selects the pre-push fixture in the Legion command's test binary.
const PrepushFixtureName = "legion-prepush-fixture"

// PrepushFixture names the kit's trust list and test deadline. The other paths are under the
// same directory as the symlink that starts the executable. Only the test binary reads this file.
type PrepushFixture struct {
	TrustedList string
	Deadline    string
}
