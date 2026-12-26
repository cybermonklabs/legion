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

export interface IssueRecord {
  key: string;
  project: string;
  title: string | null;
  status: string | null;
  ancestors: string[] | null;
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
  changedSessions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<SessionKey>;
  intervalRevisions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<IntervalRevision>;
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
  memberships(cut: ReadCut, signal: AbortSignal): AsyncIterable<MembershipRecord>;
  experiments?(cut: ReadCut, signal: AbortSignal): AsyncIterable<ExperimentMembership>;
  experimentHosts?: { modern: string; legacy: string | null };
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
  coverage(cut: ReadCut, signal: AbortSignal): Promise<CoverageRecord[]>;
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
