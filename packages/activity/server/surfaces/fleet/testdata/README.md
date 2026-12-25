# Fleet ClickHouse recordings

From `packages/activity`, run `bun test server/surfaces/fleet/sql.test.ts` without a store credential.
Run `bun server/surfaces/fleet/sql-controls.ts` with `tq` configured for the team store.
Set `ACTIVITY_RECORD_FLEET_SQL=1` to re-record, then format `recorded-sql.json` with Biome.
