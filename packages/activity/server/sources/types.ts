import type { ExperimentMembership } from "./experiments";

export interface ReadCut {
  from: number;
  to: number;
  previous: number | null;
  observedAt?: number;
  previousTo?: number;
  sessions?: readonly SessionKey[];
  issueKeys?: readonly string[];
}

/**
 * An issue as its public events give it: the project of its newest event and the title, status
 * and ancestors of its newest snapshot (`ancestors` null: no snapshot).
 */
export interface IssueRecord {
  key: string;
  project: string;
  title: string | null;
  status: string | null;
  ancestors: string[] | null;
  /**
   * Where the events that gave the project and the snapshot stand in the store's order of the
   * issue's events (issue time, event ID, write time), as text that sorts in that order. A read
   * after a previous refresh (`previous` set) gives an issue from its new events only, so the
   * writer keeps the newer of its kept and new answers by these. A row without them is the whole
   * answer for its issue.
   */
  order?: { newest: string; snapshot: string | null };
}

/** `other` is a link kind the store gave that this version does not name. */
export type Evidence = "title" | "folder" | "parent" | "claim" | "other";

export interface SessionKey {
  host: string;
  sessionId: string;
}

export interface WorkReplacementCandidate extends SessionKey {
  completeThrough: number;
  since?: number;
}

export interface PriorIntervalRevision extends SessionKey {
  revision: string;
}

export interface IntervalRevision extends SessionKey {
  revision: string;
  certified?: boolean;
  // The newest classifier result refuses the session; it stays uncertified until reclassified.
  refused?: boolean;
}

/** One claim of an issue by a session: from the claim to its release, or open (`to` null). */
export interface ClaimPeriod {
  from: number;
  to: number | null;
}

export interface MembershipRecord extends SessionKey {
  issueKey: string;
  title: string | null;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: Evidence[];
  /** The store's claim periods of a root claim row; none before the store records them. */
  claimPeriods?: readonly ClaimPeriod[];
  /**
   * The link's span in whole milliseconds rounded up, against which the time of a claim of its
   * issue by its session is tested: a claim in it adds the word `claim`. Without it, the span is
   * `startedAt` to `endedAt`.
   */
  claimSpan?: { from: number; to: number | null };
  /**
   * A read of named sessions only: the latest end of the session's transcript rows from batches
   * loaded before the observation that started before the window's end, or null without one. The
   * link is in a later window by its transcript exactly when this is after that window's start,
   * until a batch of the session loads.
   */
  transcriptTo?: number | null;
}

/**
 * A live link of the window that the reader does not publish: its issue key is not canonical, it
 * has no transcript host, or the reader could not read the row. The writer keeps these, with the
 * link's stored span, to count the window's rejected links when a refresh reads only some sessions'
 * links again.
 */
export interface RejectedLink extends SessionKey {
  issueKey: string;
  invalidKey: boolean;
  noHost: boolean;
  unreadable: boolean;
  /** The link's stored start and end, as `MembershipRecord` has them; null when unreadable. */
  startedAt: number | null;
  endedAt: number | null;
  /** As `MembershipRecord.transcriptTo`, from a read of named sessions only. */
  transcriptTo?: number | null;
}

/** The window's rejected links by cause, and the host of every link that has one. */
export interface LinkCoverage {
  invalidKey: number;
  noHost: number;
  unreadable: number;
  hosts: readonly string[];
}

/** A claim of an issue by a session, at the claim's issue time. */
export interface ClaimRecord {
  issueKey: string;
  sessionId: string;
  at: number;
}

export interface ActivityRecord extends SessionKey {
  at: number;
  count: number;
}

export interface ClassifiedInterval {
  from: number;
  to: number;
  state: string;
  classifier: string;
  revision?: string;
}

// A source yields each session's intervals together, so the writer keeps one session in memory.
export interface SessionIntervals extends SessionKey {
  // The first start and last end of the classifier's whole result, which can extend past the window.
  classified: { from: number; to: number };
  intervals: ClassifiedInterval[];
}

export type RecoveryReadOperation = "proofs" | "interval sizes" | "intervals";

/** The revision caps recovery at the newest result observed for this session. */
export type RecoverableWorkCut = Omit<ReadCut, "sessions"> & {
  sessions: readonly (SessionKey & { revision?: string })[];
  /** Ends historical recovery for this refresh without cancelling ordinary reads. */
  recoveryDeadline?: AbortSignal;
  /** Reports keys whose recovery read failed after its bounded retries. */
  onReadFailure?: (
    sessions: readonly SessionKey[],
    cause: unknown,
    operation: RecoveryReadOperation,
    budgetExhausted?: boolean
  ) => void;
};

/** The commit time through which the stored result can count work. */
export type RecoverableWork = SessionIntervals & { completeThrough: number };

/** The retained successful revision and its committed transcript frontier. */
export type RecoverableWorkProof = SessionKey & { revision: string; completeThrough: number };

export interface MarkerRecord {
  issueKey: string;
  id: string;
  at: number;
  kind: string;
  label: string;
  href: string | null;
  host?: string;
  sessionId?: string;
}

export interface CoverageRecord {
  source: string;
  host: string | null;
  through: number | null;
  // A certified boundary can precede the end of the refresh window.
  completeThrough?: number;
  state: "complete" | "partial" | "unknown";
  detail: string | null;
}

export interface TranscriptCursor {
  at: number;
  id: string;
}
export interface TranscriptSpan extends SessionKey {
  from: number;
  to: number;
}
export interface TranscriptRecord extends TranscriptCursor {
  kind: string;
  text: string;
}

export interface Sources {
  /**
   * The sessions whose rows a store write at or after `cut.previous` and before `cut.observedAt`
   * may have moved: a batch loaded or still loading, a reset, an invalidation, a link in any
   * state. The writer gives the time it reads as `observedAt`, so a write after its observation
   * that its reads see is named. The store's read starts `storeVisibilityMarginMs` before
   * `previous` and has no upper bound, so it names later writes too; reading one again is harmless.
   */
  changedSessions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<SessionKey>;
  intervalRevisions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<IntervalRevision>;
  /**
   * The sessions with a classifier result from run `since` on (a revision is the run that wrote
   * the result, and the classifier runs one at a time), or null when the store wrote a classifier
   * epoch since `cut.previous`, which can move every session's answer.
   */
  revisionChanges?(cut: ReadCut, since: string, signal: AbortSignal): Promise<SessionKey[] | null>;
  workReplacements?(
    cut: ReadCut,
    candidates: readonly WorkReplacementCandidate[],
    signal: AbortSignal
  ): AsyncIterable<SessionKey>;
  previousIntervals?(
    cut: Omit<RecoverableWorkCut, "sessions">,
    revisions: readonly PriorIntervalRevision[],
    signal: AbortSignal
  ): AsyncIterable<SessionIntervals>;
  issues(cut: ReadCut, signal: AbortSignal): AsyncIterable<IssueRecord>;
  /**
   * Claims of issues by sessions: every claim, or after a previous refresh (`previous` and
   * `previousTo` set) those the store wrote since its observation or that were issued since its
   * window's end. The writer keeps the claims it read and marks links with them.
   */
  claims?(cut: ReadCut, signal: AbortSignal): AsyncIterable<ClaimRecord>;
  /**
   * The live links of the window, or with `cut.sessions` those of the named sessions only, by the
   * same rules, each with its session's transcript end (`transcriptTo`). `onRejected` receives
   * each link the reader does not publish.
   */
  memberships(
    cut: ReadCut,
    signal: AbortSignal,
    onRejected?: (link: RejectedLink) => void
  ): AsyncIterable<MembershipRecord>;
  experiments?(cut: ReadCut, signal: AbortSignal): AsyncIterable<ExperimentMembership>;
  experimentHosts?: { modern: string; legacy: string | null };
  /**
   * What decides the experiment read's answer besides the store's rows
   * (`experimentSourceDefinition`). The writer keeps experiment rows only from a read of the same
   * definition; without one it reads every member on each refresh.
   */
  experimentDefinition?: string;
  activity(cut: ReadCut, signal: AbortSignal): AsyncIterable<ActivityRecord>;
  intervals(cut: ReadCut, signal: AbortSignal): AsyncIterable<SessionIntervals>;
  recoverableWork?(cut: RecoverableWorkCut, signal: AbortSignal): AsyncIterable<RecoverableWork>;
  recoverableWorkProofs?(
    cut: RecoverableWorkCut,
    signal: AbortSignal
  ): AsyncIterable<RecoverableWorkProof>;
  markers(cut: ReadCut, signal: AbortSignal): AsyncIterable<MarkerRecord>;
  /**
   * The stage visit marks of one project's issues. Stage marks are marks, not measures: a writer
   * publishes without a project's stage marks when this read fails, and says so.
   */
  stageMarkers?(
    cut: ReadCut,
    project: string,
    signal: AbortSignal,
    /**
     * Called as the store refuses one issue for memory, with the time of the refusal. A refusal is
     * a property of the issue, so a caller may leave it out of its next reads; a read that then
     * fails for another reason has already reported what the store said.
     */
    onRefused?: (issueKey: string, at: number) => void
  ): AsyncIterable<MarkerRecord>;
  /**
   * The coverage of each source. The issue-link line counts the window's rejected links and the
   * host lines include every link's host: from `links` when the writer gives them, else from the
   * last membership read, which then must have read every link of the window.
   */
  coverage(cut: ReadCut, signal: AbortSignal, links?: LinkCoverage): Promise<CoverageRecord[]>;
  transcriptSpans?(cut: ReadCut, signal: AbortSignal): AsyncIterable<TranscriptSpan>;
  /**
   * Of `cut.sessions`, those the store shows at the cut. A session whose newest batch is still
   * loading is not shown, because the store keeps one row per session; the writer then keeps its
   * last data rather than reading its absence as an end.
   */
  visibleSessions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<SessionKey>;
  transcript(
    host: string,
    sessionId: string,
    from: number,
    to: number,
    after: TranscriptCursor | null,
    limit: number,
    signal: AbortSignal,
    observedAt?: number
  ): Promise<TranscriptRecord[]>;
}
