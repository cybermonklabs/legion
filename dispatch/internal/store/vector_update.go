package store

import (
	"slices"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
)

const vectorUpdateVersion = 20261220063613

const vectorUpdate = `
do $$
declare
  installed text;
  parts int[];
begin
  select extversion into installed from pg_extension where extname = 'vector';
  if installed is null then
    return;
  end if;
  parts := (regexp_match(installed, '^([0-9]+)\.([0-9]+)\.([0-9]+)$'))::int[];
  if parts is null or parts >= array[0, 8, 7] then
    return;
  end if;
  if not exists (select from pg_available_extensions where name = 'vector') then
    return;
  end if;
  if not exists (
    select from pg_extension_update_paths('vector')
     where source = installed and target = '0.8.7' and path is not null
  ) then
    return;
  end if;
  begin
  alter extension vector update to '0.8.7';
  exception when insufficient_privilege then null;
  end;
end
$$;
`

func withVectorUpdate(migrations []pgmigrate.Migration) []pgmigrate.Migration {
	updated := slices.Clone(migrations)
	for i, migration := range updated {
		if migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(c pgmigrate.Covered) bool { return c.Version == vectorUpdateVersion }) {
			updated[i].SQL += vectorUpdate
		}
	}
	return updated
}
