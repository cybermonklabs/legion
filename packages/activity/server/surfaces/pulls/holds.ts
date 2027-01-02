import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, pageSize } from "../../../shared/contract";
import { HttpError } from "../../http";
import { type Bindings, iso, type SelectionRead, staleGeneration } from "../../selection";
import {
  type HeadApproval,
  headApproval,
  pullRepoSchema,
  unknownJobCompletionTime,
} from "./contract";
import {
  behindIn,
  issuesOf,
  type PullAt,
  pulledCut,
  pullsAt,
  pullsCoverage,
  reviewWritesUnknownAt,
} from "./read";
import { holdsSql, type PreparedHold } from "./schema";
import { unitUrl } from "./units";

export type PullHold = {
  kind: "check" | "review" | "queue";
  /** check: the workflow or job name; review: the reviewer's login; queue: the action's reason. */
  label: string;
  /** check: `failure` or `timed_out`; review: `changes_requested`; queue: the action. */
  outcome: string;
  /** The native time, or null when the source has none. */
  at: string | null;
  /** The store's receipt time. */
  receivedAt: string;
  startedAt?: string;
  availableAt?: string;
  timeReason?: string;
  url: string;
};
/** A pull request behind (`behind`) changed after its rows were prepared, and no refresh has read it again. */
export type OpenPull = {
  repo: string;
  number: number;
  title: string | null;
  draft: boolean;
  /** The credited issues in the selection's scope, from the current credit census. */
  issueKeys: string[];
  updatedAt: string | null;
  url: string;
  hold: PullHold | null;
  behind: boolean;
  /** The newest review decision on the pull request at the cutoff; null when none is recorded. */
  decision: PullAt["decision"];
  headApproval?: HeadApproval;
};
export type MergedPull = {
  repo: string;
  number: number;
  title: string | null;
  issueKeys: string[];
  mergedAt: string;
  url: string;
  behind: boolean;
};
export type PullHolds = {
  open: {
    rows: OpenPull[];
    next: string | null;
    total: number;
    held: number;
    /** The credited pull requests in scope whose state at the cutoff is unknown; in no list. */
    unknown: number;
  };
  merged: { rows: MergedPull[]; next: string | null; total: number };
  /**
   * The credited pull requests of the selection that are behind, with the earliest change among
   * them, or null when none is. Their hold, state and decision are those of their kept rows.
   */
  behind: { count: number; since: string } | null;
  /** The Pulls coverage rows that the `/api/pulls` receipt adds. */
  coverage: Coverage[];
};

type Options = {
  observedAt: number;
  since?: number;
  openAfter?: string;
  mergedAfter?: string;
  limit?: number;
  additionalMergedKeys?: readonly Pick<MergedPull, "repo" | "number">[];
};

type List = "open" | "merged";

type HoldRow = {
  repo: string;
  number: number;
  kind: PullHold["kind"];
  label: string;
  outcome: string;
  at: number | null;
  received: number;
  started: number | null;
  available: number | null;
  eventKind: "decision" | "attempt" | "job" | null;
  eventId: string | null;
  runId: string | null;
  attempt: number | null;
};

const openPosition = z.tuple([
  z.union([z.literal(0), z.literal(1)]),
  z.int().nullable(),
  pullRepoSchema,
  z.int().positive(),
]);
type OpenPosition = z.infer<typeof openPosition>;
const mergedPosition = z.tuple([z.int(), pullRepoSchema, z.int().positive()]);
type MergedPosition = z.infer<typeof mergedPosition>;

const pullUrl = (repo: string, number: number) => `https://github.com/${repo}/pull/${number}`;

function invalidParameter(name: string) {
  return new HttpError(400, "invalid_parameter", `Supply one valid ${name} value.`);
}

function preparedHold({ repo, number, prepared }: PullAt): HoldRow | null {
  const row = prepared as PullAt["prepared"] & PreparedHold;
  if (row.hold_kind === null) return null;
  return {
    repo,
    number,
    kind: row.hold_kind,
    label: row.hold_label,
    outcome: row.hold_outcome,
    at: row.hold_at,
    received: row.hold_received,
    started: row.hold_started,
    available: row.hold_available,
    eventKind: row.hold_event_kind,
    eventId: row.hold_event_id,
    runId: row.hold_run_id,
    attempt: row.hold_attempt,
  };
}

function holdsAt(
  db: Database,
  open: readonly PullAt[],
  observed: number,
  options: Parameters<typeof holdsSql>[1]
) {
  if (open.length === 0) return new Map<string, HoldRow>();
  const rows = db
    .query<HoldRow, Bindings>(`WITH targets AS (
        SELECT value ->> 0 AS repo, value ->> 1 AS number, value ->> 2 AS head
        FROM json_each($targets)
      ), ${holdsSql("targets", options)}
      SELECT repo, number, kind, label, outcome, at, received, started, available,
        event_kind AS eventKind, event_id AS eventId, run_id AS runId, attempt
      FROM holds`)
    .all({
      targets: JSON.stringify(open.map(({ repo, number, head }) => [repo, number, head])),
      observed,
    });
  return new Map(rows.map((row) => [`${row.repo}#${row.number}`, row]));
}

function compareOpen(a: OpenPosition, b: OpenPosition) {
  if (a[0] !== b[0]) return b[0] - a[0];
  if (a[1] !== b[1]) {
    if (a[1] === null) return 1;
    if (b[1] === null) return -1;
    return b[1] - a[1];
  }
  if (a[2] !== b[2]) return a[2] < b[2] ? -1 : 1;
  return a[3] - b[3];
}

function compareMerged(a: MergedPosition, b: MergedPosition) {
  if (a[0] !== b[0]) return a[0] - b[0];
  if (a[1] !== b[1]) return a[1] < b[1] ? -1 : 1;
  return a[2] - b[2];
}

function decodeToken(token: string): unknown {
  try {
    return JSON.parse(Buffer.from(token, "base64url").toString("utf8"));
  } catch {
    return undefined;
  }
}

const invalidContinuation = () =>
  new HttpError(
    400,
    "invalid_cursor",
    "Use the continuation from the previous page of the same list and selection."
  );

function continuation<T>(
  token: string,
  position: z.ZodType<T>,
  generation: string,
  selection: string
): T {
  const parsed = /^[A-Za-z0-9_-]+$/.test(token)
    ? z.tuple([z.string().min(1), z.string().min(1), position]).safeParse(decodeToken(token))
    : undefined;
  if (!parsed?.success) throw invalidContinuation();
  const [tokenGeneration, tokenSelection, after] = parsed.data;
  if (tokenGeneration !== generation) throw staleGeneration();
  if (tokenSelection !== selection) throw invalidContinuation();
  return after;
}

/**
 * The open credited pull requests in the selection, each with the one recorded thing that holds
 * it, and those merged in `[since, window end)`; `since` defaults to the window start. Call inside
 * the caller's `withSelection` transaction. It reads the state and hold records visible at
 * `observedAt`, limited to the last saved Pulls observation. A pull request with no record
 * received or superseded after the cutoff uses its prepared hold. Only the others read their
 * records at the cutoff with `pullsAt` and `holdsSql`.
 *
 * The data is that of the Pulls surface's last kept preparation (`surfacePreparation(db, "pulls")`):
 * after a failed Pulls refresh it is older than the receipt's generation, and while a fill is not
 * complete (its `completeFrom`), a pull request the refresh has not loaded yet has no record. Such
 * a pull request never has a hold, and its state is unknown (it counts in `open.unknown`) except
 * at the generation cutoff when the census has merged or closed it. The credit coverage row's
 * `through` is that preparation's census read, and the row is `partial` while a credited pull
 * request in the selection is not loaded.
 *
 * Each list has at most `limit` rows (50 by default), and an opaque continuation bound
 * to the generation, scope, window, cutoff, `since` and list. With `openAfter` the open list
 * continues and the merged list has no rows; with `mergedAfter`, the reverse. A continuation from
 * another generation throws 409 `stale_generation`; one from another selection or list throws
 * 400 `invalid_cursor`.
 */
export function readPullHolds(db: Database, read: SelectionRead, options: Options): PullHolds {
  const { observedAt: requested, openAfter, mergedAfter } = options;
  if (!Number.isFinite(requested)) throw invalidParameter("observedAt");
  if (requested > read.observedAt)
    throw new HttpError(
      400,
      "invalid_observation",
      `The observation time must be at or before ${iso(read.observedAt)}.`
    );
  const since = options.since ?? read.from;
  if (!Number.isFinite(since)) throw invalidParameter("since");
  const limit = options.limit ?? pageSize;
  if (!Number.isInteger(limit) || limit < 1) throw invalidParameter("limit");
  const size = limit;
  const cut = pulledCut(db);
  const observedAt = Math.min(requested, cut.observedAt);
  const reviewWritesUnknown = reviewWritesUnknownAt(cut, observedAt);
  const preparedRead = { ...read, observedAt: cut.observedAt };
  const { generation, scope } = read.receipt;
  if (openAfter !== undefined && mergedAfter !== undefined)
    throw new HttpError(400, "invalid_cursor", "Continue one list at a time.");
  const selection = (list: List) =>
    JSON.stringify(["pulls/holds", list, scope, read.from, read.to, requested, since]);
  const token = (list: List, position: unknown) =>
    Buffer.from(JSON.stringify([generation, selection(list), position])).toString("base64url");
  const openAfterPosition =
    openAfter === undefined
      ? null
      : continuation(openAfter, openPosition, generation, selection("open"));
  const mergedAfterPosition =
    mergedAfter === undefined
      ? null
      : continuation(mergedAfter, mergedPosition, generation, selection("merged"));
  const behind = behindIn(db, read);
  const atCutoff = pullsAt(db, preparedRead, observedAt, { merged: true, reviewWritesUnknown });
  const open = atCutoff
    .filter((pull) => pull.state === "open" || pull.state === "draft")
    .map((pull) => {
      const saved = preparedHold(pull);
      const restate =
        pull.moved || !cut.jobCompletionKnown || (reviewWritesUnknown && saved?.kind === "review");
      return { pull, saved, restate };
    });
  const restated = holdsAt(
    db,
    open.filter(({ restate }) => restate).map(({ pull }) => pull),
    observedAt,
    { reviewWritesUnknown, jobCompletionKnown: cut.jobCompletionKnown }
  );
  const openRows = open
    .map(({ pull, saved, restate }) => {
      const hold = restate ? (restated.get(`${pull.repo}#${pull.number}`) ?? null) : saved;
      const position: OpenPosition = [
        hold === null ? 0 : 1,
        hold === null ? pull.updated : (hold.at ?? hold.received),
        pull.repo,
        pull.number,
      ];
      return { pull, hold, position };
    })
    .sort((a, b) => compareOpen(a.position, b.position));
  let mergeCandidates = atCutoff;
  if (options.additionalMergedKeys?.length) {
    const scopeKeys = new Set(atCutoff.map(({ repo, number }) => `${repo}#${number}`));
    const exactCensusKeys = options.additionalMergedKeys.filter(
      ({ repo, number }) => !scopeKeys.has(`${repo}#${number}`)
    );
    if (exactCensusKeys.length > 0) {
      mergeCandidates = [
        ...atCutoff,
        ...pullsAt(db, preparedRead, observedAt, {
          exactCensusKeys,
          merged: true,
          decisions: false,
        }),
      ];
    }
  }
  const mergedRows = mergeCandidates
    .flatMap((pull) =>
      pull.state === "merged" &&
      pull.mergedAt !== null &&
      pull.mergedAt >= since &&
      pull.mergedAt < read.to
        ? [{ pull, position: [pull.mergedAt, pull.repo, pull.number] as MergedPosition }]
        : []
    )
    .sort((a, b) => compareMerged(a.position, b.position));
  const openPage =
    mergedAfter === undefined
      ? openRows
          .filter(
            ({ position }) =>
              openAfterPosition === null || compareOpen(position, openAfterPosition) > 0
          )
          .slice(0, size + 1)
      : [];
  const mergedPage =
    openAfter === undefined
      ? mergedRows
          .filter(
            ({ position }) =>
              mergedAfterPosition === null || compareMerged(position, mergedAfterPosition) > 0
          )
          .slice(0, size + 1)
      : [];
  const openIssues = issuesOf(
    db,
    read,
    openPage.map(({ pull }) => pull)
  );
  const mergedIssues = issuesOf(
    db,
    read,
    mergedPage.map(({ pull }) => pull)
  );
  const lastOpen = openPage[size - 1];
  const lastMerged = mergedPage[size - 1];
  return {
    open: {
      rows: openPage.slice(0, size).map(
        ({ pull, hold }, index): OpenPull => ({
          repo: pull.repo,
          number: pull.number,
          title: pull.title,
          draft: pull.state === "draft",
          issueKeys: JSON.parse(openIssues[index] ?? "[]") as string[],
          updatedAt: pull.updated === null ? null : iso(pull.updated),
          url: pullUrl(pull.repo, pull.number),
          behind: behind.keys.has(`${pull.repo}#${pull.number}`),
          decision: pull.decision,
          ...headApproval(pull.decision),
          hold:
            hold === null
              ? null
              : {
                  kind: hold.kind,
                  label: hold.label,
                  outcome: hold.outcome,
                  at: hold.at === null ? null : iso(hold.at),
                  receivedAt: iso(hold.received),
                  ...(hold.started === null ? {} : { startedAt: iso(hold.started) }),
                  ...(hold.available === null ? {} : { availableAt: iso(hold.available) }),
                  ...(hold.eventKind === "job" &&
                    hold.at === null && {
                      timeReason: unknownJobCompletionTime,
                    }),
                  url:
                    hold.eventKind === null || hold.eventId === null
                      ? pullUrl(pull.repo, pull.number)
                      : unitUrl({
                          repo: pull.repo,
                          number: pull.number,
                          kind: hold.eventKind,
                          id: hold.eventId,
                          runId: hold.runId,
                          attempt: hold.attempt,
                        }),
                },
        })
      ),
      next: openPage.length > size && lastOpen ? token("open", lastOpen.position) : null,
      total: openRows.length,
      held: openRows.filter(({ hold }) => hold !== null).length,
      unknown: atCutoff.filter((pull) => pull.state === "unknown").length,
    },
    merged: {
      rows: mergedPage.slice(0, size).map(
        ({ pull }, index): MergedPull => ({
          repo: pull.repo,
          number: pull.number,
          title: pull.title,
          issueKeys: JSON.parse(mergedIssues[index] ?? "[]") as string[],
          mergedAt: iso(pull.mergedAt as number),
          url: pullUrl(pull.repo, pull.number),
          behind: behind.keys.has(`${pull.repo}#${pull.number}`),
        })
      ),
      next: mergedPage.length > size && lastMerged ? token("merged", lastMerged.position) : null,
      total: mergedRows.length,
    },
    behind: behind.summary,
    coverage: pullsCoverage(db, preparedRead, observedAt, cut, atCutoff),
  };
}
