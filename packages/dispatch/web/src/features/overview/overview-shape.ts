/**
 * The shape the Overview route reads.
 *
 * Dispatch generates its request and response shapes from the Go route table
 * (`api/hand-written-shapes.md`), so this file is a placeholder and not an exception to that
 * rule: the reads live under `internal/dispatch/activityoverview/` and are being written
 * separately. When they land, the generated document carries these shapes and this file goes,
 * with the page's props typed from `@legion/contracts` instead. It sits under the feature and
 * not under `web/src/api`, so the grep that lists hand-written wire shapes does not read it.
 */

/** What one figure of the page may claim, in the shared coverage shape the page renders. */
export interface Coverage {
  /** The source the figure reads, in the reader's words. */
  readonly source: string;
  /** The time the figure is true through; null when it says nothing. */
  readonly through: string | null;
  readonly state: "complete" | "partial" | "unknown";
  /** The gap of a partial figure, or the reason an unknown one shows no value. */
  readonly detail: string | null;
}

export type NotMergedReason =
  | "failing_check"
  | "changes_requested"
  | "out_of_queue"
  | "waits_for_issue"
  | "draft"
  | "reason_not_known"
  | "no_approval"
  | "approved"
  | "no_recorded_reason";

export interface MergedPull {
  readonly repository: string;
  readonly number: number;
  readonly title: string | null;
  readonly href: string;
  readonly mergedAt: string;
}

export interface OpenPull {
  readonly repository: string;
  readonly number: number;
  readonly title: string | null;
  readonly href: string;
  readonly reason: NotMergedReason;
  /** The record that holds it, in the reader's words; null when none is recorded. */
  readonly hold: string | null;
}

export interface NotMergedGroup {
  readonly reason: NotMergedReason;
  readonly label: string;
  readonly count: number;
  readonly rows: readonly OpenPull[];
  readonly hasMore: boolean;
}

/** One issue row: a tree that moved since the checkpoint, with its own numbers. */
export interface IssueRow {
  readonly key: string;
  readonly title: string | null;
  readonly href: string;
  /** Null when the issues done are unknown. */
  readonly done: boolean | null;
  /** Null when the merges are unknown. */
  readonly merges: number | null;
  readonly newestMerge: string | null;
  /** The newest merge first. */
  readonly pulls: readonly MergedPull[];
  /** This issue's own open pull requests by reason, the largest first. */
  readonly openByReason: readonly { reason: NotMergedReason; label: string; count: number }[];
  /** The agent time of this tree in the period, in whole milliseconds; null when not measured. */
  readonly agentMs: number | null;
}

export interface DoneIssue {
  readonly key: string;
  readonly title: string | null;
  readonly href: string;
  readonly done: boolean;
  readonly merges: number;
}

export interface OverviewRead {
  /** The checkpoint the lists start from, and the cutoff they are true through. */
  readonly checkpoint: string;
  readonly asOf: string;
  readonly claims: {
    readonly merged: Coverage;
    readonly finished: Coverage;
    readonly production: Coverage;
    readonly openPulls: Coverage;
    readonly counts: Coverage;
    readonly shouldMove: Coverage;
    readonly agentHours: Coverage;
  };
  /** Null when the figure's claim is unknown: a figure with no value shows none. */
  readonly done: { readonly merged: number; readonly finished: number } | null;
  readonly production: {
    readonly inProduction: number;
    readonly partly: number;
    readonly waiting: number;
    readonly notKnown: number;
    readonly reasons: readonly { reason: string; merges: number }[];
    readonly newestDeployAt: string | null;
  } | null;
  readonly notMerged: {
    readonly total: number;
    readonly groups: readonly NotMergedGroup[];
  } | null;
  readonly openWork: { readonly open: number; readonly blocked: number } | null;
  readonly shouldMove: { readonly count: number; readonly unclaimed: number } | null;
  /**
   * Null where nothing read the list, and an empty list where a source answered and named no
   * row: an empty list says none exist, and absent data must say it was not read.
   */
  readonly rows: readonly IssueRow[] | null;
  readonly rowsTotal: number | null;
  readonly rowsHaveMore: boolean;
  readonly doneByIssue: readonly DoneIssue[] | null;
  readonly doneHaveMore: boolean;
}
