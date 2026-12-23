package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// hookCodeNames are the codes only a test hook answers (apicode.HookCodes, which the testhooks
// build alone declares), by their /api/v2 names. TestTheHookCodeNamesAreTheHookCodes holds the
// list to that build's.
var hookCodeNames = []string{
	"DURATION_INPUT",
	"FRAME_INPUT",
	"NOTHING_TO_AGE",
	"PAUSE_ARMED",
	"PAUSE_NOT_ARMED",
	"PAUSE_POINT_INPUT",
	"QUEUED_ON_BUS",
	"SLOW_WRITE_CUT_OFF",
	"TEST_HOOK_FAILED",
	"TEST_HOOKS_OFF",
	"WAIT_INPUT",
}

// The two public documents, /api/v1's and /api/v2's, describe the API a deployment serves, which
// holds no test hook, and they are the same in both builds: no operation carries x-test-hook, no
// path holds /_test, and no code only a hook answers is in an x-refusal-codes list, the /api/v2
// document's own (components) or an operation's. A client rendered from a public document offers
// no hook.
func TestThePublicDocumentsHoldNoTestHook(t *testing.T) {
	t.Parallel()
	files, err := renderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	public := map[string]bool{OpenAPIDocumentPath: false, OpenAPIV2DocumentPath: false}
	for _, file := range files {
		if _, isPublic := public[file.Path]; !isPublic {
			continue
		}
		public[file.Path] = true
		var document openAPIDocumentForTest
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("read %s: %v", file.Path, err)
		}
		if len(document.Paths) == 0 {
			t.Fatalf("%s holds no path, so this walk read nothing", file.Path)
		}
		hookCodeIn := func(where string, codes map[string]any) {
			for _, code := range hookCodeNames {
				if _, listed := codes[code]; listed {
					t.Errorf("%s: %s lists the test hooks' code %s", file.Path, where, code)
				}
			}
		}
		hookCodeIn("components.x-refusal-codes", document.Components.RefusalCodes)
		for pattern, item := range document.Paths {
			if strings.Contains(pattern, "/_test") {
				t.Errorf("%s holds the hook path %s", file.Path, pattern)
			}
			for method, operation := range item {
				name := strings.ToUpper(method) + " " + pattern
				if operation.TestHook {
					t.Errorf("%s: %s carries x-test-hook", file.Path, name)
				}
				hookCodeIn(name+"'s x-refusal-codes", operation.RefusalCodes)
			}
		}
	}
	for path, rendered := range public {
		if !rendered {
			t.Errorf("RenderOpenAPI rendered no %s", path)
		}
	}
}
