import type { Database } from "bun:sqlite";
import { withheldWords } from "../../../../shared/contract";
import { HttpError } from "../../../http";
import { withdrawnIssues } from "../../../model/issue-timeline";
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
  /** Whether the check-in's credit records are current, so the credit at merge can be read. */
  credits: boolean;
  /** Whether the work records are current, so an open prerequisite can hold a pull request. */
  prerequisites: boolean;
  /** Whether every source of the open pull requests is ready, so a row with no hold has none. */
  searched: boolean;
  /** Whether to read how far each merge has reached the running builds of its programs. */
  production: boolean;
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
 * The one reason an open pull request is not merged. Its latest review decision decides only when
 * every source is ready: none recorded is no approval, and an approval is approved. A decision the
 * Pulls surface cannot name, because the newest decision record is a dismissal, leaves the reason
 * not known; a requested change with no hold record is no recorded reason.
 */
function notMergedReason(
  pull: OpenPull,
  hold: PullHold | null,
  searched: boolean
): NotMergedReason {
  if (hold !== null) return holdReasons[hold.kind];
  if (pull.draft) return "draft";
  if (!searched) return "reason_not_known";
  if (pull.decision === "approved") return "approved";
  if (pull.decision === null) return "no_approval";
  if (pull.decision === "unknown") return "reason_not_known";
  return "no_recorded_reason";
}

/** What a dependency hold names in place of a prerequisite that a recorded hold withdraws. */
const withheldPrerequisite = `a prerequisite withheld because ${withheldWords}`;
const count = new Intl.NumberFormat("en-GB").format;

/**
 * What a dependency hold says: the prerequisite it names, and how many other open prerequisites
 * there are, without naming them, with how many of them are withheld.
 */
export function dependencyLabel(
  issueKey: string,
  blocker: string,
  more: number,
  moreWithheld: number
) {
  const which =
    moreWithheld === 0
      ? ""
      : `, ${more === 1 ? "" : `${count(moreWithheld)} of them `}withheld because ${withheldWords}`;
  const others =
    more > 0 ? ` and ${count(more)} more open prerequisite${more === 1 ? "" : "s"}${which}` : "";
  return `${issueKey} waits on ${blocker}${others}`;
}

function dependencyHold(
  db: Database,
  read: SelectionRead,
  rows: readonly OpenPull[],
  { observedAt, dispatchOrigin }: PullsInput
): Map<string, PullHold> {
  const unheld = rows.filter(({ hold }) => hold === null).flatMap(({ issueKeys }) => issueKeys);
  const waiting = openPrerequisites(db, [...new Set(unheld)], read.to, observedAt);
  // A prerequisite can be an issue of another project, so a hold may withdraw it.
  const withheld = withdrawnIssues(db, [
    ...new Set([...waiting.values()].flatMap((e) => [e.blocker, ...e.others])),
  ]);
  const holds = new Map<string, PullHold>();
  for (const row of rows) {
    if (row.hold !== null) continue;
    const edge = row.issueKeys.map((key) => waiting.get(key)).find((found) => found !== undefined);
    if (!edge) continue;
    const blocker = withheld.has(edge.blocker) ? withheldPrerequisite : edge.blocker;
    holds.set(`${row.repo}#${row.number}`, {
      kind: "dependency",
      label: dependencyLabel(
        edge.issueKey,
        blocker,
        edge.others.length,
        edge.others.filter((key) => withheld.has(key)).length
      ),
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
  const withdrawn = withdrawnIssues(
    db,
    credits.flatMap(({ credit }) => (credit === null ? [] : [credit]))
  );
  return new Map(
    credits.map(({ pull, credit }) => [
      pull,
      credit !== null && withdrawn.has(credit) ? null : credit,
    ])
  );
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
 * that was received before the observation time names it. It names none while a recorded hold
 * withdraws that issue's project.
 */
export function readPulls(
  db: Database,
  read: SelectionRead,
  input: PullsInput
): CheckinPulls | null {
  let source: PullHolds;
  try {
    source = input.reader(db, read, {
      observedAt: input.observedAt,
      since: input.since,
      limit: Number.MAX_SAFE_INTEGER,
    });
  } catch (cause) {
    if (cause instanceof HttpError && cause.code === "pulls_unavailable") return null;
    throw cause;
  }
  const dependencies = input.prerequisites
    ? dependencyHold(db, read, source.open.rows, input)
    : new Map<string, PullHold>();
  const credits = input.credits
    ? creditAtMerge(db, read, source.merged.rows, input.observedAt)
    : new Map<string, string | null>();
  const open = source.open.rows.map((row) => {
    const hold: PullHold | null = row.hold
      ? {
          kind: row.hold.kind,
          label: row.hold.label,
          outcome: row.hold.outcome,
          at: row.hold.at,
          receivedAt: row.hold.receivedAt,
          href: row.hold.url,
        }
      : (dependencies.get(`${row.repo}#${row.number}`) ?? null);
    const pull: CheckinOpenPull = {
      repository: row.repo,
      number: row.number,
      title: row.title,
      issueKeys: row.issueKeys,
      href: row.url,
      draft: row.draft,
      updatedAt: row.updatedAt,
      hold,
    };
    return { pull, reason: notMergedReason(row, hold, input.searched) };
  });
  const production = input.production
    ? readProduction(
        db,
        source.merged.rows.map((row) => ({ repository: row.repo, number: row.number }))
      )
    : null;
  const merged: CheckinMerged[] = source.merged.rows.map((row) => {
    const placement = production?.rows.get(`${row.repo.toLowerCase()}#${row.number}`);
    return {
      repository: row.repo,
      number: row.number,
      title: row.title,
      issueKeys: row.issueKeys,
      href: row.url,
      creditAtMerge: credits.get(`${row.repo}#${row.number}`) ?? null,
      mergedAt: row.mergedAt,
      production:
        input.buildObservation && placement && production && placement.deployed !== null
          ? { ...placement, observedAt: iso(production.readThrough) }
          : (placement ?? null),
    };
  });
  return {
    open,
    merged,
    counts: {
      open: source.open.total,
      merged: source.merged.total,
      unknown: source.open.unknown,
    },
    behind: source.behind,
    coverage: source.coverage,
    production,
  };
}
