import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import type { Coverage } from "../../../shared/contract";
import { createHandler } from "../../http";
import type { RefreshStep } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { pullsListSchema } from "./contract";
import { migrations, routes } from "./index";
import { preparePulls } from "./schema";

/** The repository of a row that names none. */
export const fixtureRepo = "cybermonklabs/legion";
/** The window of each publish; its end is the generation cutoff. */
const generationFrom = Date.parse("2026-12-22T21:03:51.187Z");
const generationTo = Date.parse("2026-12-23T21:03:51.187Z");

/** A credit of the census, to STARLING-7502 in project STARLING unless it names another. */
export type CreditRow = {
  repo?: string;
  number: number;
  issue?: string;
  project?: string;
  terminal?: "merged" | "closed";
  terminalAt?: number;
};
/** A GitHub pull state receipt. */
export type SnapshotRow = {
  repo?: string;
  number: number;
  id?: string;
  title?: string | null;
  state: string;
  updated: number | null;
  merged?: number | null;
  received: number;
  head?: string | null;
};
/** One version of a unit, visible from its receipt unless `visible` says otherwise. */
export type EventRow = {
  repo?: string;
  number: number;
  id: string;
  kind: string;
  label?: string;
  outcome: string | null;
  native: number | null;
  received: number;
  visible?: number;
  until?: number | null;
  unknownFrom?: number;
  revision?: string | null;
  runId?: string;
  attempt?: number;
};
/** A pull request recorded as behind: changed at `changedAt`, not read again since. */
export type BehindRow = { repo?: string; number: number; changedAt: number };
/** A merge queue or auto-merge action. */
export type QueueRow = {
  repo?: string;
  number: number;
  id?: string;
  action: string;
  reason?: string;
  native: number | null;
  received: number;
};
/**
 * The rows of the Pulls tables of one publish. Each credited pull request is loaded unless
 * `unloaded` names it as `repo#number`. With `prepareEach`, `preparePulls` gets each credited pull
 * request by name, as an incremental refresh names those it read, instead of `"all"`.
 */
export type PullsRows = {
  credits: CreditRow[];
  snapshots?: SnapshotRow[];
  events?: EventRow[];
  queue?: QueueRow[];
  behind?: BehindRow[];
  unloaded?: string[];
  prepareEach?: boolean;
};

const headers = { "Tailscale-User-Login": "tester@example.com" };

const sources: Sources = {
  async *issues() {
    yield {
      key: "STARLING-7502",
      project: "STARLING",
      title: "Known issue",
      status: "in_progress",
      ancestors: ["STARLING-55"],
    };
  },
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

const store: StoreReader = async function* () {
  yield* [];
  throw new Error("The rows fixture reads only the read model.");
};

function writeRows(db: Database, rows: PullsRows, windowFrom: number) {
  for (const table of [
    "pulls_credit",
    "pulls_snapshot",
    "pulls_event",
    "pulls_queue",
    "pulls_load",
    "pulls_behind",
  ])
    db.run(`DELETE FROM ${table}`);
  const behind = db.query("INSERT INTO pulls_behind (repo, number, changed_at) VALUES (?, ?, ?)");
  for (const row of rows.behind ?? [])
    behind.run(row.repo ?? fixtureRepo, row.number, row.changedAt);
  const credit = db.query(`INSERT OR IGNORE INTO pulls_credit
    (repo, number, issue_key, project, terminal, terminal_at) VALUES (?, ?, ?, ?, ?, ?)`);
  const load = db.query(`INSERT OR IGNORE INTO pulls_load (repo, number, window_from, earliest)
    VALUES (?, ?, ?, NULL)`);
  const unloaded = new Set(rows.unloaded ?? []);
  for (const row of rows.credits) {
    const repo = row.repo ?? fixtureRepo;
    credit.run(
      repo,
      row.number,
      row.issue ?? "STARLING-7502",
      row.project ?? "STARLING",
      row.terminal ?? null,
      row.terminalAt ?? null
    );
    if (!unloaded.has(`${repo}#${row.number}`)) load.run(repo, row.number, windowFrom);
  }
  const snapshot = db.query(`INSERT INTO pulls_snapshot
    (repo, number, id, title, search, state, updated, merged_at, received, head_sha)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
  for (const row of rows.snapshots ?? []) {
    const repo = row.repo ?? fixtureRepo;
    const title = row.title ?? null;
    snapshot.run(
      repo,
      row.number,
      row.id ?? `fact-${row.number}-${row.received}`,
      title,
      `${repo}#${row.number} ${title ?? ""}`.toLowerCase(),
      row.state,
      row.updated,
      row.merged ?? null,
      row.received,
      row.head ?? null
    );
  }
  const event = db.query(`INSERT INTO pulls_event
    (repo, number, undated, timeline, id, visible, received, until, unknown_from, kind, label,
      outcome, revision, run_id, attempt)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
  for (const row of rows.events ?? [])
    event.run(
      row.repo ?? fixtureRepo,
      row.number,
      row.native === null ? 1 : 0,
      row.native ?? row.received,
      row.id,
      row.visible ?? row.received,
      row.received,
      row.until ?? null,
      row.unknownFrom ?? null,
      row.kind,
      row.label ?? "label",
      row.outcome,
      row.revision ?? null,
      row.runId ?? null,
      row.attempt ?? null
    );
  const queue = db.query(`INSERT INTO pulls_queue
    (repo, number, id, action, reason, native, received) VALUES (?, ?, ?, ?, ?, ?, ?)`);
  for (const row of rows.queue ?? [])
    queue.run(
      row.repo ?? fixtureRepo,
      row.number,
      row.id ?? `fact-queue-${row.number}-${row.received}`,
      row.action,
      row.reason ?? "",
      row.native,
      row.received
    );
}

/** A read model the real core published from rows, with its routes. */
export interface PublishedRows {
  db: Database;
  generation: string;
  /** GET `/api/<path>`; the selection is root STARLING-7502 over 24 hours unless `params` names one. */
  get(path: string, params?: Record<string, string>): Promise<Response>;
  /** The coverage of the `/api/pulls` receipt with `params`. */
  pullsCoverage(params?: Record<string, string>): Promise<Coverage[]>;
  /** Publish a new generation from the same rows, or from `rows`; its ID. */
  republish(rows?: PullsRows): Promise<string>;
}

/** Publish `rows` through the real core and `preparePulls`, and give the read model to `use`. */
export async function publishRows<T>(
  rows: PullsRows,
  use: (published: PublishedRows) => T | Promise<T>
): Promise<T> {
  let current = rows;
  const step: RefreshStep = {
    surface: "pulls",
    async prepare(cut) {
      const written = current;
      return (db, generation) => {
        const before = db.query<{ repo: string; number: number }, []>(
          "SELECT repo, number FROM pulls_pull"
        );
        const named = written.prepareEach
          ? [
              ...before.all(),
              ...written.credits.map(({ repo = fixtureRepo, number }) => ({ repo, number })),
            ]
          : "all";
        writeRows(db, written, cut.from);
        const observedAt = cut.observedAt ?? cut.to;
        preparePulls(db, { generation, captured: observedAt, observedAt }, named);
        return undefined;
      };
    },
  };
  const registry = registerSurfaces([{ routes, migrations, refresh: () => [step] }], store);
  const writer = registry.openWriter(":memory:");
  const publish = async () =>
    (
      await writer.refresh(
        sources,
        { from: generationFrom, to: generationTo, observedAt: generationTo },
        new AbortController().signal
      )
    ).id;
  try {
    const generation = await publish();
    const handler = createHandler(registry.routes({ model: writer, sources }));
    const get = (path: string, params: Record<string, string> = {}) => {
      const search = new URLSearchParams({
        ...(params.project || params.scope ? {} : { root: "STARLING-7502" }),
        ...(params.hours || params.from ? {} : { hours: "24" }),
        ...params,
      });
      return handler(new Request(`http://localhost/api/${path}?${search}`, { headers }));
    };
    return await use({
      db: writer.db,
      generation,
      get,
      async pullsCoverage(params = {}) {
        const response = await get("pulls", params);
        const body: unknown = await response.json();
        assert.equal(response.status, 200, JSON.stringify(body));
        return pullsListSchema.parse(body).receipt.coverage;
      },
      republish(next) {
        if (next) current = next;
        return publish();
      },
    });
  } finally {
    writer.close();
  }
}
