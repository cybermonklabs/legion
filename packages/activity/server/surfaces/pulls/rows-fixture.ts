import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import type { Coverage, Selection } from "../../../shared/contract";
import { createHandler, HttpError } from "../../http";
import type { RefreshStep } from "../../model";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { pullsListSchema } from "./contract";
import { type PullHold, type PullHolds, readPullHolds } from "./holds";
import { migrations, routes } from "./index";
import { preparePulls, pullsEligibilityVersion } from "./schema";

/** The repository of a row that names none. */
export const fixtureRepo = "cybermonklabs/legion";
/** The window of each publish; its end is the generation cutoff. */
export const generationFrom = Date.parse("2026-12-22T21:03:51.187Z");
export const generationTo = Date.parse("2026-12-23T21:03:51.187Z");
/** The selection of a read that names none: root STARLING-7502 (in project STARLING, under STARLING-55), 24 hours. */
export const fixtureSelection: Selection = {
  scope: { kind: "roots", roots: ["STARLING-7502"] },
  window: { hours: 24 },
};

/** A time on the window's last UTC day, 2026-12-23, given as `HH:MM:SS`. */
export const at = (clock: string) => Date.parse(`2026-12-23T${clock}Z`);
export const iso = (time: number) => new Date(time).toISOString();
export const pullUrl = (number: number, repo = fixtureRepo) =>
  `https://github.com/${repo}/pull/${number}`;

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

/** A credit to STARLING-7502 of each pull request of the fixture's repository. */
export const credited = (...numbers: number[]): CreditRow[] =>
  numbers.map((number) => ({ number }));

/** An open pull state receipt, received 5 s after its update (08:00 when it has none). */
export const openState = (
  number: number,
  updated: number | null,
  head: string | null = null
): SnapshotRow => ({
  number,
  state: "open",
  updated,
  received: (updated ?? at("08:00:00")) + 5_000,
  head,
});

/** The hold of an open pull request in `result`; it fails when the pull request is not open. */
export function holdOf(result: PullHolds, number: number, repo = fixtureRepo): PullHold | null {
  const row = result.open.rows.find((pull) => pull.repo === repo && pull.number === number);
  assert(row, `${repo}#${number} is not an open pull request at this cutoff.`);
  return row.hold;
}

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

type HoldsOptions = Partial<Parameters<typeof readPullHolds>[2]>;

/** A read model the real core published from rows, with its routes and the holds reader. */
export interface PublishedRows {
  db: Database;
  generation: string;
  /** GET `/api/<path>`; the selection is root STARLING-7502 over 24 hours unless `params` names one. */
  get(path: string, params?: Record<string, string>): Promise<Response>;
  /** `readPullHolds` at the generation cutoff unless `options` names another, in `selection`. */
  holds(options?: HoldsOptions, selection?: Selection): PullHolds;
  /** The coverage of the selection's own receipt, and `readPullHolds` in the same read. */
  withBase(options?: HoldsOptions, selection?: Selection): [Coverage[], PullHolds];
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
        db.run(
          "INSERT OR REPLACE INTO pulls_newest_cut (singleton, observed_at, eligibility_version) VALUES (1, ?, ?)",
          [observedAt, pullsEligibilityVersion]
        );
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
    const withBase = (
      options: HoldsOptions = {},
      selection = fixtureSelection
    ): [Coverage[], PullHolds] =>
      withSelection(writer, selection, (read) => [
        read.receipt.coverage,
        readPullHolds(writer.db, read, { observedAt: read.observedAt, ...options }),
      ]);
    return await use({
      db: writer.db,
      generation,
      get,
      holds: (options, selection) => withBase(options, selection)[1],
      withBase,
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

/** The status and code of the `HttpError` that `read` throws. */
export function refusal(read: () => unknown): [number, string] {
  try {
    read();
  } catch (error) {
    if (error instanceof HttpError) return [error.status, error.code];
    throw error;
  }
  throw new Error("The read was not refused.");
}
