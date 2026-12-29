//go:build testhooks

package apicode

import (
	"slices"
	"testing"
)

// A test hook's code keeps the rule every code keeps (TestAV2NameHasOneStatus) beside All's codes,
// and none shares a v2 name with a code of All: All is what the public documents list, and a
// hook's name among them would put a hook's refusal in a document that describes no hook.
func TestAHookCodeNameHasOneStatusAndIsNoCodeOfAll(t *testing.T) {
	hooks := HookCodes()
	if len(hooks) == 0 {
		t.Fatal("HookCodes is empty, so this walk read nothing")
	}
	for _, clash := range v2NameClashes(append(All(), hooks...)) {
		t.Error(clash)
	}
	for _, hook := range hooks {
		if slices.ContainsFunc(All(), func(code Code) bool { return code.Name() == hook.Name() }) {
			t.Errorf("the test hooks' code %s is named by a code of All too", hook)
		}
	}
}
