package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAWriteScopedTokenCannotNamePeopleOfAnUnreadProject(t *testing.T) {
	t.Parallel()
	f := newNamedPersonFixture(t)
	for _, row := range []struct {
		name string
		sees []string
		want bool
	}{
		{name: "still a member", sees: []string{namedPersonProject}, want: true},
		{name: "no longer a member"},
	} {
		t.Run(row.name, func(t *testing.T) {
			viewer := model.Viewer{Person: accessRestricted, Restricted: true, Sees: row.sees}
			ctx := withHeldViewer(t.Context(), viewer)
			holdListedProject(ctx, viewer, namedPersonProject)
			if held, _ := viewerFrom(ctx); !access.ViewerReads(held, namedPersonProject) {
				t.Fatal("test did not exercise a project-scoped write allowed to reach the handler")
			}
			target := func() (string, error) { return namedPersonProject, nil }
			s := &server{deps: f.deps}
			got, err := s.allowedProjectLogin(ctx, accessOwner, target)
			if row.want && (err != nil || got != accessOwner) {
				t.Errorf("visible project owner: %q, %v; want accepted", got, err)
			}
			if !row.want && err == nil {
				t.Errorf("project scope alone confirmed the owner: %q", got)
			}
		})
	}
}
