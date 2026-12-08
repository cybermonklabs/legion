package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheCopyPolicyIsSetOnceBeforeTheHarnessStarts(t *testing.T) {
	t.Parallel()
	always := func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	for _, row := range []struct {
		name       string
		shouldPing func(context.Context, pgxpool.ShouldPingParams) bool
	}{
		{"nil policy", nil},
		{"copy policy", always},
	} {
		t.Run(row.name, func(t *testing.T) {
			var fixture harness
			if err := fixture.setCopyPolicy(row.shouldPing); err != nil {
				t.Fatalf("first policy: %v", err)
			}
			if err := fixture.setCopyPolicy(always); err == nil {
				t.Fatal("a second policy was accepted")
			}
			policy := fixture.start()
			if (policy == nil) != (row.shouldPing == nil) {
				t.Fatal("the refused setter changed the original policy")
			}
			if policy != nil && !policy(context.Background(), pgxpool.ShouldPingParams{}) {
				t.Fatal("the harness did not retain the copy policy")
			}
		})
	}
	var initialized harness
	initialized.start()
	if err := initialized.setCopyPolicy(always); err == nil {
		t.Fatal("a policy was accepted after the harness started")
	}
	if initialized.start() != nil {
		t.Fatal("the late setter changed the initialized harness's policy")
	}
}
