import { readFileSync } from "node:fs";

import { type BlockSchema, DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts";
import type { Browser } from "@playwright/test";

import { baseUrl } from "./api";
import {
  type DispatchProcess,
  dispatchProcesses,
  harnessProcessCount,
  pinnedTo,
} from "./harness-processes";
import { sql } from "./psql";
import { expect } from "./test";
import { openRoomProbe, type RoomProbe } from "./witness/room-probe";

export const ADDED_TYPE = "claim";

export const NEWER_TYPE = "future";

export function documentWithAddedType(line: string): string {
  return `# Notes\n\n:::${ADDED_TYPE}{#c1}\n${line}\n:::\n`;
}

const shippedSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf-8"
  )
) as BlockSchema;

export const builtSchemaVersion: number = shippedSchema.version;

export const newerSchemaVersion = builtSchemaVersion + 1;

export async function installedSchema(process?: DispatchProcess): Promise<BlockSchema> {
  const response = await fetch(new URL("/api/v1/schema/blocks", baseUrl), {
    headers: process === undefined ? {} : pinnedTo(process),
  });
  if (!response.ok) {
    throw new Error(`GET /api/v1/schema/blocks answered ${response.status}`);
  }
  return (await response.json()) as BlockSchema;
}

export async function installedVersion(process?: DispatchProcess): Promise<number> {
  return (await installedSchema(process)).version;
}

export async function servesType(name: string, process?: DispatchProcess): Promise<boolean> {
  return (await installedSchema(process)).types.some((type) => type.name === name);
}

export async function servesAddedType(process?: DispatchProcess): Promise<boolean> {
  return servesType(ADDED_TYPE, process);
}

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

const migrationWriter = `'{"kind": "system", "id": "e2e-supertag-migration"}'::jsonb`;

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

export const listenerApplicationPrefix = "dispatch-listener ";

export async function listeners(): Promise<string[]> {
  const rows = await sql(
    `select application_name from pg_stat_activity
     where datname = current_database() and application_name like '${listenerApplicationPrefix}%'
     order by backend_start, application_name`
  );
  return rows === "" ? [] : rows.split("\n");
}

export async function processStartTimes(): Promise<string> {
  return sql(
    `select instance::text || ' started ' || started_at from server_processes order by started_at, instance`
  );
}

const STAGED_TYPE = "plan_role";

export const STAGED_TYPE_REFUSAL = `this Dispatch build reads typed block "${STAGED_TYPE}" but cannot write it yet`;

function stagedCreatableSince(schema: BlockSchema): number | undefined {
  const staged = schema.types.find((type) => type.name === STAGED_TYPE);
  return staged === undefined ? undefined : (staged.creatable_since ?? 1);
}

export function shippedStagedCreatableSince(): number {
  const since = stagedCreatableSince(shippedSchema);
  if (since === undefined) {
    throw new Error(`blocks.json declares no ${STAGED_TYPE}`);
  }
  return since;
}

async function writeCreatableSince(
  kind: "supertag" | "attribute",
  id: string,
  version: number
): Promise<void> {
  if (!Number.isSafeInteger(version) || version < 1) {
    throw new Error(`invalid block schema version ${version}`);
  }
  await sql(
    `update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', to_jsonb(${version}::int))
     where kind = '${kind}' and id = '${id}'
       and attributes->>'creatable_since' is distinct from '${version}'`
  );
}

export async function whileKindCreatable<T>(
  browser: Browser,
  probedArtifactId: string,
  kind: string,
  act: () => Promise<T>
): Promise<T> {
  const shipped = shippedSchema.types.find((type) => type.name === kind);
  if (shipped === undefined) throw new Error(`blocks.json declares no ${kind}`);
  const shippedCreatable = shipped.creatable_since ?? 1;
  const processes = harnessProcessCount === 2 ? dispatchProcesses : [undefined];
  const served = async () =>
    Promise.all(
      processes.map(async (process) => {
        const schema = await installedSchema(process);
        const declared = schema.types.find((type) => type.name === kind);
        if (declared === undefined) {
          throw new Error(`Process ${process ?? "a"} serves schema ${schema.version} without ${kind}`);
        }
        return declared.creatable_since ?? 1;
      })
    );
  await served();
  const switchTo = async (creatable: number, written: () => void = () => undefined) => {
    const probes: RoomProbe[] = [];
    try {
      for (const process of processes) {
        probes.push(await openRoomProbe(browser, process ?? "a", probedArtifactId, "alice"));
      }
      await expect
        .poll(
          () =>
            probes.every(
              (probe) => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0
            ),
          { message: `every switch probe of ${kind} took its room's state` }
        )
        .toBe(true);
      for (const probe of probes) {
        expect(probe.failure(), `the switch probe on ${probe.process}`).toBeUndefined();
        expect(probe.closes, `the switch probe on ${probe.process}`).toEqual([]);
      }
      await writeCreatableSince("supertag", kind, creatable);
      written();
      await expect.poll(served).toEqual(processes.map(() => creatable));
      for (const probe of probes) {
        await expect
          .poll(
            () => probe.closes.some((close) => close.code === DOCUMENT_SCHEMA_CLOSE_CODE),
            `the switch of ${kind} to creatable_since ${creatable} closed the document sockets of process ${probe.process}`
          )
          .toBe(true);
      }
    } finally {
      await Promise.all(probes.map((probe) => probe.close()));
    }
  };
  let lowered = false;
  try {
    await switchTo(builtSchemaVersion, () => {
      lowered = true;
    });
    const result = await act();
    await switchTo(shippedCreatable);
    return result;
  } catch (error) {
    if (lowered) {
      await writeCreatableSince("supertag", kind, shippedCreatable).catch((restore: unknown) => {
        throw new AggregateError([error, restore], `${kind}'s creatable_since stays lowered`);
      });
    }
    throw error;
  }
}

export async function stageType(): Promise<void> {
  await writeCreatableSince("supertag", STAGED_TYPE, newerSchemaVersion);
}

export async function restoreStagedType(): Promise<void> {
  await writeCreatableSince("supertag", STAGED_TYPE, shippedStagedCreatableSince());
}

export async function servedStagedCreatableSince(): Promise<number | undefined> {
  return stagedCreatableSince(await installedSchema());
}

export function shippedTaskPullRequest() {
  const attribute = shippedSchema.types.find((type) => type.name === "plan_task")?.attributes
    .pull_request;
  if (attribute?.since === undefined || attribute.creatable_since === undefined) {
    throw new Error(
      "blocks.json declares no plan_task.pull_request with since and creatable_since"
    );
  }
  return { ...attribute, since: attribute.since, creatable_since: attribute.creatable_since };
}

export async function setTaskPullRequestCreatableSince(version: number): Promise<void> {
  await writeCreatableSince("attribute", "plan_task/pull_request", version);
}
