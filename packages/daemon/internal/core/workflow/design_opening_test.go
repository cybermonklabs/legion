package workflow

import "testing"

func TestDesignOpening(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                              string
		open, started, required, approved bool
		wantOpen, wantFirst               bool
	}{
		{"approval before work", false, false, true, true, false, false},
		{"work before approval", false, true, true, false, false, false},
		{"both facts", false, true, true, true, true, true},
		{"work in a project without approvals", false, true, false, false, true, true},
		{"later draft", true, true, true, false, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			open, first := DesignOpening(test.open, test.started, test.required, test.approved)
			if open != test.wantOpen || first != test.wantFirst {
				t.Fatalf("open = %t and first open = %t, want %t and %t", open, first, test.wantOpen, test.wantFirst)
			}
		})
	}
}
