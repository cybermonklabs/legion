package clikit_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func TestCheckPathTakesAGroupAndAVerbOrARootVerb(t *testing.T) {
	for _, path := range [][]string{{"issue", "update"}, {"artifact", "approve"}, {"legion", "daemon", "restart"}, {"read"}, {"api"}, {"check", "create"}} {
		if err := clikit.CheckPath("dispatch", path); err != nil {
			t.Errorf("CheckPath(dispatch, %q) refused a command path: %v", path, err)
		}
	}
}

func TestCheckPathNamesEachWrongPath(t *testing.T) {
	cases := []struct {
		path []string
		want string
	}{
		{[]string{"issue", "frob"}, "want an entity and a verb"},
		{[]string{"issue"}, "want an entity and a verb"},
		{[]string{"a", "b", "c", "update"}, "want an entity and a verb"},
		{[]string{"update", "issue", "set"}, "update must be a fixed grouping noun"},
		{[]string{"run"}, "want an entity and a verb"},
	}
	for _, tc := range cases {
		err := clikit.CheckPath("dispatch", tc.path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("CheckPath(dispatch, %q) = %v, want an error naming %q", tc.path, err, tc.want)
		}
	}
	if err := clikit.CheckPath("cipher", []string{"run", "create"}); err == nil || !strings.Contains(err.Error(), "run must be a fixed grouping noun") {
		t.Errorf("CheckPath(cipher, run create) = %v, want a root verb refused as a grouping noun", err)
	}
	if err := clikit.CheckPath("dispatch", []string{"check", "item", "create"}); err == nil || !strings.Contains(err.Error(), "check must be a fixed grouping noun") {
		t.Errorf("CheckPath(dispatch, check item create) = %v, want a verb refused as the namespace of a three-word path", err)
	}
}
