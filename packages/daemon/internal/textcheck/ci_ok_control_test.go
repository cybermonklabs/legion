package textcheck

import "testing"

// The ci-ok control A of INFRA-5794's check a-ci-ok, run by its tester at fb7cde5c: a temporary
// branch adds this test so that one step of the text-checks job fails, and ci-ok must fail naming
// text-checks. The branch is deleted after its run.
func TestTheCIOkControlFailsOnPurpose(t *testing.T) {
	t.Fatal("the ci-ok control A of INFRA-5794 fails on purpose")
}
