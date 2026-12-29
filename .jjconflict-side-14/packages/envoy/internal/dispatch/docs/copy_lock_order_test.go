package docs

import (
	"context"
	"slices"
	"testing"
)

func TestProjectsInLockOrderFollowsTheLockID(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, c := range []struct{ in, want []string }{
		{[]string{"CCKH", "KLVN", "CCKH"}, []string{"KLVN", "CCKH"}},
		{[]string{"MBHM", "HNDC"}, []string{"HNDC", "MBHM"}},
	} {
		got, err := ProjectsInLockOrder(ctx, tx, c.in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, c.want) {
			t.Fatalf("ProjectsInLockOrder(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
