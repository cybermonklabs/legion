import assert from "node:assert/strict";
import type { ApiRoute } from "../../../shared/routes";
import { type PullsDetail, type PullsList, pullsDetailSchema, pullsListSchema } from "./contract";
import {
  type CreditRow,
  type EventRow,
  fixtureRepo,
  publishRows,
  type QueueRow,
  type SnapshotRow,
} from "./rows-fixture";

/** Milliseconds of an ISO time. */
export const ms = Date.parse;
/** The repository of a row that names none. */
export const repo = fixtureRepo;
/** The pull request number of a row that names none. */
export const number = 97031;

type OfPull<T> = Omit<T, "number"> & { number?: number };
/** A credit (as `CreditRow`) of pull request `number` unless it names another. */
export type Credit = OfPull<CreditRow>;
/** A pull state receipt (as `SnapshotRow`) of pull request `number` unless it names another. */
export type Snapshot = OfPull<SnapshotRow>;
/** A row of `pulls_event` (as `EventRow`) of pull request `number`, with no outcome unless given. */
export type Event = OfPull<Omit<EventRow, "outcome">> & { outcome?: string | null };
/** A queue action (as `QueueRow`) of pull request `number`, with no native time unless given. */
export type Queue = OfPull<Omit<QueueRow, "native">> & { native?: number | null };

/**
 * `publishRows` for the routes of one pull request: each row names pull request `number` unless
 * it names another, with no credits `number` has the one credit, and the pull requests of
 * `unloaded` (numbers in `repo`) are not loaded.
 */
export function fixture<T>(
  rows: {
    credits?: Credit[];
    snapshots?: Snapshot[];
    events?: Event[];
    queue?: Queue[];
    unloaded?: number[];
  },
  use: (input: {
    generation: string;
    get(path: ApiRoute, params?: Record<string, string>): Promise<Response>;
    republish(): Promise<string>;
  }) => Promise<T>
) {
  const pull = <R extends { number?: number }>(row: R) => ({
    ...row,
    number: row.number ?? number,
  });
  return publishRows(
    {
      credits: (rows.credits ?? [{}]).map(pull),
      snapshots: rows.snapshots?.map(pull),
      events: rows.events?.map((row) => ({ ...pull(row), outcome: row.outcome ?? null })),
      queue: rows.queue?.map((row) => ({ ...pull(row), native: row.native ?? null })),
      unloaded: rows.unloaded?.map((unloaded) => `${repo}#${unloaded}`),
    },
    ({ generation, get, republish }) => use({ generation, get, republish: () => republish() })
  );
}

/** The list a response carries, after checking it answered 200 with the list schema. */
export async function listOf(response: Response): Promise<PullsList> {
  const body: unknown = await response.json();
  assert.equal(response.status, 200, JSON.stringify(body));
  return pullsListSchema.parse(body);
}

/** The detail a response carries, after checking it answered 200 with the detail schema. */
export async function detailOf(response: Response): Promise<PullsDetail> {
  const body: unknown = await response.json();
  assert.equal(response.status, 200, JSON.stringify(body));
  return pullsDetailSchema.parse(body);
}

/** The status and error code of a refused response. */
export async function refusal(response: Response) {
  const body = (await response.json()) as { error?: { code?: string } };
  return [response.status, body.error?.code];
}

/** The detail parameters of pull request `number` in generation `generation`. */
export const pullParams = (generation: string) => ({ repo, number: String(number), generation });
