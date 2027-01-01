package access

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func projectMadePrivateFunctionBody() string {
	return `
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	return null;
end
`
}

func TestTheMadePrivateTriggerIsTheBodyGoRenders(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	var source string
	var settings []string
	if err := database.Pool.QueryRow(ctx, `
		select prosrc, coalesce(proconfig, '{}') from pg_proc where proname = 'record_project_made_private'`).Scan(&source, &settings); err != nil {
		t.Fatalf("read record_project_made_private: %v", err)
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if held, rendered := words(source), words(projectMadePrivateFunctionBody()); held != rendered {
		t.Errorf("record_project_made_private's body differs from projectMadePrivateFunctionBody: a migration must replace the function\nheld:     %s\nrendered: %s", held, rendered)
	}
	if want := []string{"search_path=pg_catalog, public, pg_temp"}; !slices.Equal(settings, want) {
		t.Errorf("record_project_made_private runs with the settings %q, want %q alone, since it runs as its owner", settings, want)
	}

	var deferrable, deferred bool
	if err := database.Pool.QueryRow(ctx, `
		select tgdeferrable, tginitdeferred from pg_trigger
		where tgname = 'projects_made_private_reached' and tgrelid = 'public.projects'::regclass`).Scan(&deferrable, &deferred); err != nil {
		t.Fatalf("read the trigger projects_made_private_reached: %v", err)
	}
	if !deferrable || !deferred {
		t.Errorf("projects_made_private_reached is deferrable=%t initially deferred=%t, want both: it must read the listener record as the switch's transaction leaves it", deferrable, deferred)
	}
}
