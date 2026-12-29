package docs

import "testing"

func TestValidCheckBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		branch string
		valid  bool
	}{
		{"@", false},
		{"a@b", true},
		{"@a", true},
		{"topic/@", true},
		{"@{-1}", false},
		{"Acme/widgets_V2:release/part", true},
		{"acme/one:topic/@", true},
		{"acme/widgets.git:main", false},
		{"Acme/Widgets.GIT:main", false},
		{"/one:main", false},
		{"acme/:main", false},
		{"one:main", false},
		{":main", false},
		{"acme/one:", false},
		{"acme/one/two:main", false},
		{"-acme/one:main", false},
		{"acme/..:main", false},
		{"acme/one:HEAD", false},
		{"acme/one:topic:part", false},
		{"acme/one:topic/../part", false},
	} {
		if got := validCheckBranch(row.branch); got != row.valid {
			t.Errorf("validCheckBranch(%q) = %t, want %t", row.branch, got, row.valid)
		}
	}
}
