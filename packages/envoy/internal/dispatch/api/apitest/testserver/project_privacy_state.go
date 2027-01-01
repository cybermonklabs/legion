//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func PrivacyTestStores() core.PrivacyStores {
	return core.PrivacyStores{{Subject: apitest.PrivacyTestStoreSubject}: "archive"}
}

func SeedPrivacyPreparation(t *testing.T, f AccessFixture, project, state string, revision int64) {
	t.Helper()
	if _, err := f.Database.Pool.Exec(context.Background(), `
		INSERT INTO project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		VALUES ($1, $2, $3, $4, now())`, project, revision, state, apitest.AccessOwner); err != nil {
		t.Fatalf("seed %s's privacy preparation: %v", project, err)
	}
}
