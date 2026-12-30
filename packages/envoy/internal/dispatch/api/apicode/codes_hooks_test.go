//go:build testhooks

package apicode

import (
	"fmt"
	"net/http"
	"testing"
)

func hookNameClashes(hooks []Code) []string {
	clashes := serverNameClashes(append(All(), hooks...))
	named := map[string]Code{}
	for _, code := range All() {
		if code.InV2() {
			named[code.Name()] = code
		}
	}
	for _, hook := range hooks {
		if other, taken := named[hook.Name()]; taken {
			clashes = append(clashes, fmt.Sprintf("the test hooks' code %s has the name of %s", hook, other))
		}
		named[hook.Name()] = hook
	}
	return clashes
}

// A test hook's code has a name of its own: no other hook's code, no code of All and no server or
// frame code carries it. All is what the public documents list, and a hook's name among them would
// put a hook's refusal in a document that describes no hook.
func TestAHookCodesNameIsNoOtherCodes(t *testing.T) {
	t.Parallel()
	hooks := HookCodes()
	if len(hooks) == 0 {
		t.Fatal("HookCodes is empty, so this walk read nothing")
	}
	for _, clash := range hookNameClashes(hooks) {
		t.Error(clash)
	}
	for _, row := range []struct {
		name    string
		scratch Code
	}{
		{"a second hook code of a name", hooks[0]},
		{"a hook code of an API code's name", sameInBoth(IssueNotFound.Name(), http.StatusNotFound, "")},
		{"a hook code of a server code's name", sameInBoth(SigninFailed.ServerName(), http.StatusBadRequest, "")},
	} {
		t.Run(row.name+" fails it", func(t *testing.T) {
			if clashes := hookNameClashes(append(hooks, row.scratch)); len(clashes) != 1 {
				t.Fatalf("a scratch hook code %s: clashes %q, want one", row.scratch, clashes)
			}
		})
	}
}

func TestByNameAndASetKnowEachHookCode(t *testing.T) {
	t.Parallel()
	last := NewSet(all[len(all)-1])
	for _, hook := range HookCodes() {
		if named, found := ByName(hook.Name()); !found || named != hook {
			t.Errorf("ByName(%q) = %s, %t, want the test hooks' code of that name", hook.Name(), named, found)
			continue
		}
		if last.Has(hook) {
			t.Errorf("a set of the last code of the package's own list holds the test hooks' code %s", hook)
		}
		set := NewSet(hook)
		for _, other := range HookCodes() {
			if set.Has(other) != (other == hook) {
				t.Errorf("a set of %s alone: Has(%s) = %t", hook, other, set.Has(other))
			}
		}
	}
}
