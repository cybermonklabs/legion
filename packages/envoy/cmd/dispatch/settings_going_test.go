package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_TEST_GOING_FROZEN_SEARCH": func(t *testing.T) {
		if resolveWith(t, nil).GoingFrozenSearch != nil {
			t.Fatal("a frozen search is loaded with DISPATCH_TEST_GOING_FROZEN_SEARCH unset")
		}
		path := writeFile(t, "frozen-search.jsonl", `{"project":"ACME","words":"merge window","reads":[{"answer":{}}]}`+"\n")
		refusedWith(t, map[string]string{"DISPATCH_TEST_GOING_FROZEN_SEARCH": path}, "DISPATCH_TEST_HOOKS=1 required")
		if resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_GOING_FROZEN_SEARCH": path}).GoingFrozenSearch == nil {
			t.Fatal("no frozen search is loaded from a valid file with DISPATCH_TEST_HOOKS=1")
		}
	},
})
