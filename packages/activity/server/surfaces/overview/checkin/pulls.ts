import type { Database } from "bun:sqlite";
import { HttpError } from "../../../http";
import { type Bindings, iso, type SelectionRead } from "../../../selection";
import type { MergedPull, OpenPull, PullHolds, readPullHolds } from "../../pulls/holds";
import { openPrerequisites } from "../work/read";
import type { CheckinMerged, CheckinOpenPull, PullHold } from "./contract";
import { dispatchLink } from "./links";

/** The Pull requests surface's reader of credited pull requests and what holds each open one. */
export type PullHoldsReader = typeof readPullHolds;

export type PullsInput = {
  reader: PullHoldsReader;
  since: number;
  observedAt: number;
  dispatchOrigin?: string;
};

/** The coverage source that says the Pull requests surface has no prepared records yet. */
export const pullRequestsCoverageSource = "GitHub pull requests";

function dependencyHold(
  db: Database,
  read: SelectionRead,
  rows: readonly OpenPull[],
  { observedAt, dispatchOrigin }: PullsInput
): Map<string, PullHold> {
  const unheld = rows.filter(({ hold }) => hold === null).flatMap(({ issueKeys }) => issueKeys);
  const waiting = openPrerequisites(db, [...new Set(unheld)], read.to, observedAt);
  const holds = new Map<string, PullHold>();
  for (const row of rows) {
    if (row.hold !== null) continue;
    const edge = row.issueKeys.map((key) => waiting.get(key)).find((found) => found !== undefined);
    if (!edge) continue;
    const more = edge.open - 1;
    const others = more > 0 ? ` and ${more} more open prerequisite${more === 1 ? "" : "s"}` : "";
    holds.set(`${row.repo}#${row.number}`, {
      kind: "dependency",
      label: `${edge.issueKey} waits on ${edge.blocker}${others}`,
      outcome: null,
      at: iso(edge.linkedAt),
      receivedAt: iso(edge.linkObservedAt),
      href: dispatchLink(dispatchOrigin, edge.issueKey),
    });
  }
  return holds;
}

function creditAtMerge(
  db: Database,
  read: SelectionRead,
  rows: readonly MergedPull[],
  observedAt: number
): Map<string, string | null> {
  if (rows.length === 0) return new Map();
  const credits = db
    .query<{ pull: string; credit: string | null }, [Bindings]>(`
      SELECT json_extract(p.value, '$.key') AS pull, (SELECT c.credit FROM checkin_dispatch c
        WHERE c.kind = 'issue.pull_request_attribution_changed'
          AND c.repo = json_extract(p.value, '$.repo') COLLATE NOCASE
          AND c.number = json_extract(p.value, '$.number')
          AND c.at <= json_extract(p.value, '$.at') AND c.observed < $observed
        ORDER BY c.at DESC, c.seq DESC LIMIT 1) AS credit
      FROM json_each($pulls) p`)
    .all({
      pulls: JSON.stringify(
        rows.map(({ repo, number, mergedAt }) => ({
          key: `${repo}#${number}`,
          repo,
          number,
          at: Date.parse(mergedAt),
        }))
      ),
      observed: Math.min(observedAt, read.observedAt),
    });
  return new Map(credits.map(({ pull, credit }) => [pull, credit]));
}

/**
 * The credited pull requests of the selection and what holds each open one.
 * A pull request's own record names what holds it; only when it has none does the link from its
 * issue to that issue's first open prerequisite hold it, with the time, receipt time and link of
 * the first record that holds that link at the cut.
 * A merge names the issue that Dispatch credited when it merged: Dispatch writes each credit change
 * on both issues, with the credit's target in `to`, so the latest change at or before the merge
 * that was received before the observation time names it.
 * Before the first pull request refresh the lists are empty, their counts are unknown and the
 * coverage says so, and the rest of the check-in still answers.
 */
export function readPulls(
  db: Database,
  read: SelectionRead,
  input: PullsInput,
  after: { open?: string; merged?: string } = {}
) {
  let source: PullHolds;
  try {
    source = input.reader(db, read, {
      observedAt: input.observedAt,
      since: input.since,
      ...(after.open === undefined ? {} : { openAfter: after.open }),
      ...(after.merged === undefined ? {} : { mergedAfter: after.merged }),
    });
  } catch (cause) {
    if (!(cause instanceof HttpError && cause.code === "pulls_unavailable")) throw cause;
    return {
      open: { rows: [], next: null },
      merged: { rows: [], next: null },
      counts: null,
      coverage: [
        {
          source: pullRequestsCoverageSource,
          host: null,
          through: null,
          state: "unknown" as const,
          detail: cause.message,
        },
      ],
    };
  }
  const dependencies = dependencyHold(db, read, source.open.rows, input);
  const credits = creditAtMerge(db, read, source.merged.rows, input.observedAt);
  const open: CheckinOpenPull[] = source.open.rows.map((row) => ({
    repository: row.repo,
    number: row.number,
    title: row.title,
    issueKeys: row.issueKeys,
    href: row.url,
    draft: row.draft,
    updatedAt: row.updatedAt,
    hold: row.hold
      ? {
          kind: row.hold.kind,
          label: row.hold.label,
          outcome: row.hold.outcome,
          at: row.hold.at,
          receivedAt: row.hold.receivedAt,
          href: row.hold.url,
        }
      : (dependencies.get(`${row.repo}#${row.number}`) ?? null),
  }));
  const merged: CheckinMerged[] = source.merged.rows.map((row) => ({
    repository: row.repo,
    number: row.number,
    title: row.title,
    issueKeys: row.issueKeys,
    href: row.url,
    creditAtMerge: credits.get(`${row.repo}#${row.number}`) ?? null,
    mergedAt: row.mergedAt,
  }));
  return {
    open: { rows: open, next: source.open.next },
    merged: { rows: merged, next: source.merged.next },
    counts: { open: source.open.total, merged: source.merged.total },
    coverage: source.coverage,
  };
}
