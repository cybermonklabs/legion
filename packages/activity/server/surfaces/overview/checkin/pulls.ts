import type { Database } from "bun:sqlite";
import { HttpError } from "../../../http";
import { type Bindings, iso, type SelectionRead } from "../../../selection";
import type { MergedPull, OpenPull, PullHolds, readPullHolds } from "../../pulls/holds";
import { type Production, readProduction } from "../deploys";
import { openPrerequisites } from "../work/read";
import type { CheckinMerged, CheckinOpenPull, NotMergedReason, PullHold } from "./contract";
import { dispatchLink } from "./links";

/** The Pull requests surface's reader of credited pull requests and what holds each open one. */
export type PullHoldsReader = typeof readPullHolds;

export type PullsInput = {
  reader: PullHoldsReader;
  since: number;
  observedAt: number;
  dispatchOrigin?: string;
  creditsObservedAt: number | null;
  /** Whether the work records are current, so an open prerequisite can hold a pull request. */
  prerequisites: boolean;
  /** Whether every source of the open pull requests is ready, so a row with no hold has none. */
  searched: boolean;
  merges: boolean;
  buildObservation?: boolean;
};

/** The Not merged group of each kind of hold: the Pulls holds and the Overview's prerequisite. */
export const holdReasons = {
  check: "failing_check",
  review: "changes_requested",
  queue: "out_of_queue",
  dependency: "waits_for_issue",
} as const satisfies Record<PullHold["kind"], NotMergedReason>;

/**
 * The reason an open pull request has not merged. A review approves the current head only
 * when the evidence identifies its commit.
 */
function notMergedReason(
  pull: OpenPull,
  hold: PullHold | null,
  searched: boolean
): NotMergedReason {
  if (hold !== null) return holdReasons[hold.kind];
  if (pull.draft) return "draft";
  if (!searched) return "reason_not_known";
  if (pull.decision === "approved")
    return pull.headApproval?.approved === true ? "approved" : "reason_not_known";
  if (pull.decision === null) return "no_approval";
  if (pull.decision === "unknown") return "reason_not_known";
  return "no_recorded_reason";
}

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

/** Dispatch's latest recorded credit at the merge for each listed pull request. */
export function creditAtMerge(
  db: Database,
  read: SelectionRead,
  rows: readonly Pick<MergedPull, "repo" | "number" | "mergedAt">[],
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

/** Every credited pull request of a check-in, the open ones with their Not merged reason. */
export type CheckinPulls = {
  open: { pull: CheckinOpenPull; reason: NotMergedReason }[];
  /** The oldest merge first. */
  merged: CheckinMerged[];
  counts: { open: number; merged: number; unknown: number };
  /** The pull requests whose rows the last read left behind, or null when none is behind. */
  behind: PullHolds["behind"];
  coverage: PullHolds["coverage"];
  mergeCreditGap: string | null;
  /** How far the merges have reached the running builds; null while no refresh prepared them. */
  production: Production | null;
};
/**
 * Every credited pull request of the selection, in one read, and what holds each open one, or
 * null when the Pull requests surface refuses to read this generation.
 * A pull request's own record names what holds it; only when it has none does the link from its
 * issue to that issue's first open prerequisite hold it, with the time, receipt time and link of
 * the first record that holds that link at the cut.
 * Each open row has the one reason `notMergedReason` gives it.
 * A merge names the issue that Dispatch credited when it merged: Dispatch writes each credit change
 * on both issues, with the credit's target in `to`, so the latest change at or before the merge
 * that was received before the observation time names it.
 */
export function readPulls(
  db: Database,
  read: SelectionRead,
  input: PullsInput
): CheckinPulls | null {
  const { creditsObservedAt } = input;
  const additionalMergedKeys =
    input.merges && creditsObservedAt !== null
      ? db
          .query<Pick<MergedPull, "repo" | "number">, Bindings>(`WITH ${read.scoped}
            SELECT DISTINCT lower(d.repo) AS repo, d.number
            FROM scoped s CROSS JOIN checkin_dispatch d INDEXED BY checkin_dispatch_scope
              ON d.issue_key = s.issue_key
            WHERE d.kind = 'issue.pull_request_attribution_changed'
              AND d.credit IN (SELECT issue_key FROM scoped)
              AND d.at < $to AND d.observed < $observed
              AND d.repo IS NOT NULL AND d.number IS NOT NULL`)
          .all({ ...read.bindings, observed: creditsObservedAt })
      : [];
  let source: PullHolds;
  try {
    source = input.reader(db, read, {
      observedAt: input.observedAt,
      since: input.since,
      limit: Number.MAX_SAFE_INTEGER,
      ...(additionalMergedKeys.length > 0 && { additionalMergedKeys }),
    });
  } catch (cause) {
    if (cause instanceof HttpError && cause.code === "pulls_unavailable") return null;
    throw cause;
  }
  const dependencies = input.prerequisites
    ? dependencyHold(db, read, source.open.rows, input)
    : new Map<string, PullHold>();
  const credits =
    input.merges && creditsObservedAt !== null
      ? creditAtMerge(db, read, source.merged.rows, creditsObservedAt)
      : null;
  const creditIssues = new Set(credits?.values());
  const scopedCredits = new Set(
    creditIssues.size === 0
      ? []
      : db
          .query<{ issue_key: string }, Bindings>(`WITH ${read.scoped}
            SELECT issue_key FROM scoped WHERE issue_key IN (SELECT value FROM json_each($credits))`)
          .all({ ...read.bindings, credits: JSON.stringify([...creditIssues]) })
          .map(({ issue_key }) => issue_key)
  );
  let missing = 0;
  const selected = input.merges
    ? source.merged.rows.flatMap((row) => {
        const credit = credits?.get(`${row.repo}#${row.number}`) ?? null;
        if (credits === null) return [{ row, credit }];
        if (credit === null) {
          missing += 1;
          return [];
        }
        return scopedCredits.has(credit) ? [{ row, credit }] : [];
      })
    : [];
  const open = source.open.rows.map((row) => {
    let hold = dependencies.get(`${row.repo}#${row.number}`) ?? null;
    if (row.hold !== null) {
      const { url, ...fact } = row.hold;
      hold = { ...fact, href: url };
    }
    const pull: CheckinOpenPull = {
      repository: row.repo,
      number: row.number,
      title: row.title,
      issueKeys: row.issueKeys,
      href: row.url,
      draft: row.draft,
      updatedAt: row.updatedAt,
      hold,
      ...(row.headApproval === undefined ? {} : { headApproval: row.headApproval }),
    };
    return { pull, reason: notMergedReason(row, hold, input.searched) };
  });
  const production = input.merges
    ? readProduction(
        db,
        selected.map(({ row }) => ({ repository: row.repo, number: row.number }))
      )
    : null;
  const merged: CheckinMerged[] = selected.map(({ row, credit }) => {
    const placement = production?.rows.get(`${row.repo.toLowerCase()}#${row.number}`);
    return {
      repository: row.repo,
      number: row.number,
      title: row.title,
      issueKeys: row.issueKeys,
      href: row.url,
      creditAtMerge: credit,
      mergedAt: row.mergedAt,
      production:
        input.buildObservation && placement && production && placement.deployed !== null
          ? { ...placement, observedAt: iso(production.readThrough) }
          : (placement ?? null),
    };
  });
  const mergeCreditGap = !input.merges
    ? null
    : credits === null
      ? "Dispatch credit at merge is unavailable at this cut. The count uses the saved links."
      : missing > 0
        ? `Dispatch credit at merge is missing for ${missing} pull request${missing === 1 ? "" : "s"}.`
        : null;
  return {
    open,
    merged,
    counts: {
      open: source.open.total,
      merged: merged.length,
      unknown: source.open.unknown,
    },
    behind: source.behind,
    coverage: source.coverage,
    mergeCreditGap,
    production,
  };
}
