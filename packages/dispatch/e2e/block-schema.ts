/**
 * The block schema as the store holds it, for the specs that move it under a running server:
 * `e2e/graph-store.e2e.ts` and `e2e/schema-switch.multiprocess.e2e.ts`, which apply a supertag
 * migration, and `e2e/typed-blocks.e2e.ts`, which has the store create `plan_role` only from a
 * later version than this build's (`stageType`). `makeStagedCheckAttributesCreatable` has the
 * store create the target selectors of a `check` at this build's version, where blocks.json reads
 * them and creates them only from the version after it.
 *
 * A type is data: one `supertag` node per block type and one `attribute` node per attribute it
 * holds, seeded from `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` by migration
 * 20261109051232, which also installs the trigger that announces a write to either kind. Each
 * server reads those nodes at boot and again at every announcement, and installs what it read
 * (`pmdoc/schemanodes`). So a supertag migration is SQL, and these helpers write it the way that
 * migration does.
 *
 * The migration is one of the release after this build's (`applySupertagMigration`): in one
 * transaction it raises the store to the version one past the binary's own and adds two typed
 * blocks, `claim`, which declares no since and so every build reads it, and `future`, which that
 * newer version introduces. A process of this build installs a store above its own version at its
 * own version (`pmdoc.Install`): it takes `claim`, which is what moves the schema it serves and
 * closes its document sockets, leaves `future` out, and keeps serving. The store starts at the
 * version it ships at, the binary's own, with neither type (`restoreStoreSchema`): a page of this
 * build presents that version and the highest version that reads what it creates, and a store
 * below it would leave the page read-only before anything moved.
 */
import { readFileSync } from "node:fs";

import type { BlockSchema } from "@legion/contracts";

import { baseUrl } from "./api";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { sql } from "./psql";

/** The block type the migration these specs apply adds for every build: it is no type of the
 *  shipped schema, so a document holding one is refused by a server that has not installed the
 *  new schema - which is what makes a stale process readable from outside it. */
export const ADDED_TYPE = "claim";

/** The block type the migration adds at the newer version, which a process of this build does not
 *  install. */
export const NEWER_TYPE = "future";

/** A document holding a block of the added type, as markdown. */
export function documentWithAddedType(line: string): string {
  return `# Notes\n\n:::${ADDED_TYPE}{#c1}\n${line}\n:::\n`;
}

/** The block schema this build embeds: the file the migration seeded the store from. */
const shippedSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf-8"
  )
) as BlockSchema;

/** The schema version this build embeds, read from the file the migration seeded the store from:
 *  the version it compiles into its pages, installs a store at, and the store ships at. */
export const builtSchemaVersion: number = shippedSchema.version;

/** The version the migration raises the store to: one past the binary's own. */
export const newerSchemaVersion = builtSchemaVersion + 1;

/** The schema one process serves now, read through `GET /api/v1/schema/blocks`, which answers the
 *  installed value. With `process` the read is pinned to that process of the two-process lane. */
export async function installedSchema(process?: DispatchProcess): Promise<BlockSchema> {
  const response = await fetch(new URL("/api/v1/schema/blocks", baseUrl), {
    headers: process === undefined ? {} : pinnedTo(process),
  });
  if (!response.ok) {
    throw new Error(`GET /api/v1/schema/blocks answered ${response.status}`);
  }
  return (await response.json()) as BlockSchema;
}

/** The version one process serves now. */
export async function installedVersion(process?: DispatchProcess): Promise<number> {
  return (await installedSchema(process)).version;
}

/** Whether the schema one process serves declares the block type `name`. */
export async function servesType(name: string, process?: DispatchProcess): Promise<boolean> {
  return (await installedSchema(process)).types.some((type) => type.name === name);
}

/** Whether the schema one process serves declares the added type. */
export async function servesAddedType(process?: DispatchProcess): Promise<boolean> {
  return servesType(ADDED_TYPE, process);
}

/** Puts the store back at the schema it ships with - the binary's own version, with neither type
 *  the migration adds - in one transaction: writing the nodes is what announces the change, and
 *  two writes outside a transaction announce it twice. The version is written only where it moves,
 *  so a restore that changes nothing announces nothing and no process reinstalls a schema it
 *  already serves. A caller runs it and then waits for the processes to install what it leaves. */
export async function restoreStoreSchema(): Promise<void> {
  await sql(
    "begin",
    `delete from graph_tuples where from_kind = 'attribute' and from_id like '${ADDED_TYPE}/%'`,
    `delete from graph_nodes where (kind = 'supertag' and id in ('${ADDED_TYPE}', '${NEWER_TYPE}'))
       or (kind = 'attribute' and id like '${ADDED_TYPE}/%')`,
    `update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb(${builtSchemaVersion}::int))
     where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)
       and attributes->>'version' is distinct from '${builtSchemaVersion}'`,
    "commit"
  );
}

/** The writer a migration's rows carry, as 20261109051232's seed carries one of its own. */
const migrationWriter = `'{"kind": "system", "id": "e2e-supertag-migration"}'::jsonb`;

/**
 * The supertag migration these specs apply: it adds the two types and raises every block type's
 * version to the newer one, in one transaction, so the commit is the one moment the store's schema
 * changes and a process reads either the whole of it or none. With `stopListenerOf` the listener
 * connection of that process is terminated first, in the same psql session and before the commit,
 * so that process is not listening when the notification is sent and stays on the schema it has
 * until its hub redials (`pglisten.Hub`, whose redial is why the delay ends on its own).
 */
export async function applySupertagMigration(
  options: { readonly stopListenerOf?: string } = {}
): Promise<void> {
  const stop =
    options.stopListenerOf === undefined
      ? []
      : [
          `select pg_terminate_backend(pid) from pg_stat_activity
            where datname = current_database() and application_name = '${options.stopListenerOf}'`,
        ];
  await sql(
    ...stop,
    "begin",
    `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
     values
       ('supertag', '${ADDED_TYPE}', 'supertag', 'project', 'live',
         jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
           'version', ${newerSchemaVersion}::int, 'position', 99),
         now(), ${migrationWriter}, 0),
       ('attribute', '${ADDED_TYPE}/supports', 'attribute', 'project', 'live',
         jsonb_build_object('name', 'supports', 'store_name', 'supports', 'position', 0,
           'kind', 'block[]', 'targets', jsonb_build_array('requirement')),
         now(), ${migrationWriter}, 0),
       ('supertag', '${NEWER_TYPE}', 'supertag', 'project', 'live',
         jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
           'version', ${newerSchemaVersion}::int, 'position', 98,
           'since', ${newerSchemaVersion}::int, 'creatable_since', ${newerSchemaVersion}::int),
         now(), ${migrationWriter}, 0)
     on conflict (kind, id) do update set state = 'live', attributes = excluded.attributes`,
    `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
     select 'attribute', '${ADDED_TYPE}/supports', 'attribute_of', 'supertag', '${ADDED_TYPE}',
            now(), ${migrationWriter}, 0, null, true
     where not exists (
       select 1 from graph_tuples
       where from_kind = 'attribute' and from_id = '${ADDED_TYPE}/supports' and kind = 'attribute_of'
     )`,
    `update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb(${newerSchemaVersion}::int))
     where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`,
    "commit"
  );
}

/** How a server process names its one shared listener connection in `pg_stat_activity`:
 *  `docs.ListenerApplicationPrefix` and the process's own id (`docs.Service.ProcessID`). */
export const listenerApplicationPrefix = "dispatch-listener ";

/** The listener connection of every server process on this database, oldest connection first. The
 *  harness starts its processes one after another, each serving before the next begins, so the
 *  first row is the first process started. */
export async function listeners(): Promise<string[]> {
  const rows = await sql(
    `select application_name from pg_stat_activity
     where datname = current_database() and application_name like '${listenerApplicationPrefix}%'
     order by backend_start, application_name`
  );
  return rows === "" ? [] : rows.split("\n");
}

/** Each live server process with the time it started, from the registry every process writes
 *  itself into at boot (`server_processes`, `internal/dispatch/processes`). A process that
 *  restarted writes a row with a new instance id and a later start, so comparing this across a
 *  run is how a spec proves no process restarted. */
export async function processStartTimes(): Promise<string> {
  return sql(
    `select instance::text || ' started ' || started_at from server_processes order by started_at, instance`
  );
}

/** The block type the store can stage: this build creates `plan_role`, the migrations that ship
 *  blocks.json write its creatable_since on its type node, and a write of a version after this
 *  build's there has a server of this build read the type and refuse a write that adds one. */
const STAGED_TYPE = "plan_role";

/** What this build's Dispatch says of a write that adds a `plan_role` block to a document that
 *  holds none while the store stages it (`pmdoc.refuseUncreatable`), which an upload route
 *  answers 400 INVALID_MARKDOWN. */
export const STAGED_TYPE_REFUSAL = `this Dispatch build reads typed block "${STAGED_TYPE}" but cannot write it yet`;

/** The creatable_since `schema` gives `plan_role`, 1 where it names none (as pmdoc's
 *  normalizeVersions reads it), and undefined where it declares no such type. */
function stagedCreatableSince(schema: BlockSchema): number | undefined {
  const staged = schema.types.find((type) => type.name === STAGED_TYPE);
  return staged === undefined ? undefined : (staged.creatable_since ?? 1);
}

/** The creatable_since the store ships `plan_role` with: blocks.json's, which the migration that
 *  ships blocks.json writes onto the type's node. */
export function shippedStagedCreatableSince(): number {
  const since = stagedCreatableSince(shippedSchema);
  if (since === undefined) {
    throw new Error(`blocks.json declares no ${STAGED_TYPE}`);
  }
  return since;
}

/** A node of the store's block schema and the creatable_since to write on it: a typed block's
 *  `supertag` node, whose id is the type's name, or an `attribute` node, whose id is
 *  `<type>/<attribute>`. */
interface CreatableSinceWrite {
  readonly kind: "supertag" | "attribute";
  readonly id: string;
  readonly version: number;
}

/** Writes each node's `version` as its creatable_since where it holds another one, in one
 *  statement: the write announces itself (migration 20261109051232's trigger), and the server
 *  installs the schema the nodes then build. A write that moves nothing announces nothing. */
async function writeCreatableSince(writes: readonly CreatableSinceWrite[]): Promise<void> {
  const values = writes
    .map(({ id, kind, version }) => `('${kind}', '${id}', ${version}::int)`)
    .join(", ");
  await sql(
    `update graph_nodes n set attributes = jsonb_set(n.attributes, '{creatable_since}', to_jsonb(v.version))
     from (values ${values}) as v(kind, id, version)
     where n.kind = v.kind and n.id = v.id
       and n.attributes->>'creatable_since' is distinct from v.version::text`
  );
}

/** Has the store create `plan_role` only from the version after this build's
 *  (`newerSchemaVersion`), where it ships creatable at this build: the server then reads the type
 *  and refuses a write that adds one, as a build reads a type the next release creates. A caller
 *  then waits for the server to serve it so (`servedStagedCreatableSince`), and puts it back with
 *  `restoreStagedType`. */
export async function stageType(): Promise<void> {
  await writeCreatableSince([{ id: STAGED_TYPE, kind: "supertag", version: newerSchemaVersion }]);
}

/** Puts `plan_role` back at the creatable_since the store ships it with. A caller then waits for
 *  the server to serve it so. */
export async function restoreStagedType(): Promise<void> {
  await writeCreatableSince([
    { id: STAGED_TYPE, kind: "supertag", version: shippedStagedCreatableSince() },
  ]);
}

/** The creatable_since of `plan_role` in the schema the server serves now, 1 where it names none,
 *  and undefined where it serves no such type (`stagedCreatableSince`). */
export async function servedStagedCreatableSince(): Promise<number | undefined> {
  return stagedCreatableSince(await installedSchema());
}

/** The attributes of `check` this build reads and does not create yet: blocks.json declares
 *  `ci_target`, `ci_test` and `ci_config` read from this build's version and created only from the
 *  version after it, and the migration that ships blocks.json writes those numbers on each one's
 *  attribute node, so a write that adds one to a check is refused at this build. */
const STAGED_CHECK_ATTRIBUTES = ["ci_target", "ci_test", "ci_config"] as const;

type StagedCheckAttribute = (typeof STAGED_CHECK_ATTRIBUTES)[number];

/** The attribute node of each staged attribute of `check`, with the creatable_since `version`
 *  gives it by the attribute's name. */
function checkAttributeWrites(
  version: (name: StagedCheckAttribute) => number
): CreatableSinceWrite[] {
  return STAGED_CHECK_ATTRIBUTES.map(
    (name): CreatableSinceWrite => ({
      id: `check/${name}`,
      kind: "attribute",
      version: version(name),
    })
  );
}

/** The creatable_since `schema` gives each staged attribute of `check`, by its name: 1 where it
 *  names none (as pmdoc's normalizeVersions reads it), and undefined where it declares no such
 *  attribute. */
function checkAttributesCreatableSince(
  schema: BlockSchema
): Readonly<Record<StagedCheckAttribute, number | undefined>> {
  const attributes = schema.types.find((type) => type.name === "check")?.attributes ?? {};
  const since = (name: StagedCheckAttribute) => {
    const attribute = attributes[name];
    return attribute === undefined ? undefined : (attribute.creatable_since ?? 1);
  };
  return {
    ci_config: since("ci_config"),
    ci_target: since("ci_target"),
    ci_test: since("ci_test"),
  };
}

/** The creatable_since the store ships each staged attribute of `check` with, by its name:
 *  blocks.json's, which the migration that ships blocks.json writes onto the attribute's node. */
export function shippedCheckAttributesCreatableSince(): Readonly<
  Record<StagedCheckAttribute, number>
> {
  const shipped = checkAttributesCreatableSince(shippedSchema);
  const since = (name: StagedCheckAttribute) => {
    const value = shipped[name];
    if (value === undefined) {
      throw new Error(`blocks.json declares no attribute ${name} of check`);
    }
    return value;
  };
  return {
    ci_config: since("ci_config"),
    ci_target: since("ci_target"),
    ci_test: since("ci_test"),
  };
}

/** Has the store create the staged attributes of `check` from this build's own version, where it
 *  ships them creatable only from the version after it. It is this build's version and no lower
 *  one: an attribute read from this version is created from no version before it, and a server
 *  that refuses the schema the nodes build keeps serving the one it has (`pmdoc.Install`). A
 *  caller then waits for the server to serve them so (`servedCheckAttributesCreatableSince`), and
 *  puts them back with `restoreStagedCheckAttributes`. */
export async function makeStagedCheckAttributesCreatable(): Promise<void> {
  await writeCreatableSince(checkAttributeWrites(() => builtSchemaVersion));
}

/** Puts the staged attributes of `check` back at the creatable_since the store ships them with. A
 *  caller then waits for the server to serve them so. */
export async function restoreStagedCheckAttributes(): Promise<void> {
  const shipped = shippedCheckAttributesCreatableSince();
  await writeCreatableSince(checkAttributeWrites((name) => shipped[name]));
}

/** The creatable_since of each staged attribute of `check` in the schema the server serves now, by
 *  its name (`checkAttributesCreatableSince`). */
export async function servedCheckAttributesCreatableSince(): Promise<
  Readonly<Record<StagedCheckAttribute, number | undefined>>
> {
  return checkAttributesCreatableSince(await installedSchema());
}
