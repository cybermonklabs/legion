import type { ExperimentMembership } from "./experiments";
import type { SpanCoverage } from "./spans";

export interface ReadCut {
  from: number;
  to: number;
  previous: number | null;
  observedAt?: number;
  /** Trusted maximum error in milliseconds between this observation's clock and UTC. */
  clockBoundMs?: number | null;
  previousTo?: number;
  sessions?: readonly SessionKey[];
  issueKeys?: readonly string[];
  includePullMarks?: false;
  /**
   * Set on a read of what changed whose span read must read the whole window: the previous
   * generation's span read did not succeed, so the previous observation is no span frontier.
   */
  wholeSpanRead?: true;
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

/**
 * The newest snapshot that names an issue, as the issue's own or on the ancestor chain of an issue
 * below it, with the issue's parent by that snapshot: the next issue on the chain, or null when
 * the issue is the last on a chain that runs to a top-level issue. A snapshot gives the chain as
 * it was when its issue last changed.
 */
export interface IssueParentRecord {
  key: string;
  parent: string | null;
  /**
   * False when the chain stops at this issue before a top-level issue, so the snapshot does not
   * say the issue's parent: Dispatch names at most `dispatchAncestorCap` ancestors, and an older
   * snapshot names its issue's parent with no ancestor chain. `parent` is then null.
   */
  parentKnown: boolean;
  /** The snapshot's place in the order of its issue's events, as `IssueRecord.order` gives it. */
  event: string;
  /** The issue whose snapshot it is. */
  owner: string;
  /**
   * The newest snapshot that says the issue's parent, with the parent by it, which is this record's
   * snapshot when `parentKnown` is true; null when no snapshot says it.
   */
  known: { parent: string | null; event: string; owner: string } | null;
}

/**
 * A project whose Dispatch rows the store shows, with one of its issues that the store shows a
 * life of, which the next visibility read names to find whether the store still shows it.
 */
export interface VisibleProject {
  project: string;
  issueKey: string;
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

/**
 * A session the classifier change read names. `revision` is the newest classifier run that names
 * it, when only classifier runs do; the writer then reads its revision only when it kept an older
 * one. Without it, a batch or an invalidation names the session, and the writer reads it.
 */
export interface RevisionChange extends SessionKey {
  revision?: string;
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
  sessionRowState?: SessionRowNote["state"] | "loading";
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

export interface IssueTimelineCheckpoint {
  visibilityGeneration: string;
  cursor: string;
  observedAt: number;
}

export type IssueTimelineMark = Pick<MarkerRecord, "id" | "at" | "kind" | "label" | "href">;

export interface IssueTimelineRead {
  /** A full answer has no base. A delta replaces the complete history of each named key. */
  base: string | null;
  checkpoint: IssueTimelineCheckpoint;
  /** Projects whose evidence this receipt withdraws. Omission leaves a changed revision unscoped. */
  withdrawnProjects?: readonly string[];
  replacements: readonly {
    project: string;
    issueKey: string;
    version: string;
    marks: readonly IssueTimelineMark[];
  }[];
}

export interface CoverageRecord {
  source: string;
  host: string | null;
  through: number | null;
  // A certified boundary can precede the end of the refresh window.
  completeThrough?: number;
  /**
   * A host's transcript coverage: the start of its oldest load that has not committed. A reason
   * that names the host's missing sessions gives this time beside the last committed load.
   */
  heldSince?: number;
  state: "complete" | "partial" | "unknown";
  detail: string | null;
}

/**
 * A session whose transcript row at the cut a read could not take as the store had it then
 * (`sessionRowsAtCut` in `server/sources/queries.ts`):
 * - `approximate`: a later batch's row replaced the row at the cut, a committed row proves the
 *   session, and the read took the newest row with its times clipped to the cut.
 * - `replaced`: every row the store holds of the session is of a batch the cut did not commit,
 *   though a committed batch names it.
 * - `rowless`: a committed batch names the session, and the store holds no row of it.
 * A `replaced` or `rowless` session's existence at the cut is unknown; it is no member and not
 * visible.
 */
export interface SessionRowNote extends SessionKey {
  state: "approximate" | "replaced" | "rowless";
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
  /** Checks the replica that will supply a refresh's store reads. */
  proveReplica?(signal: AbortSignal): Promise<void>;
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
   * The sessions whose classifier answer a store write may have moved since the refresh that
   * observed at `cut.previous` read its answers, as the store shows them when this read runs: a
   * batch loaded or invalidated from `storeVisibilityMarginMs` before `previous` on, a batch still
   * loading, and a result of a classifier run that the replica may have shown after that refresh's
   * read. A revision is the run that wrote the result, and a run's cut (the load and invalidation
   * blocks it covers) never moves back as the run number grows. The read finds the newest run, at
   * or below `since` (the newest run among the kept answers), whose cut is older than the cut the
   * classifier had taken by `previous` less that margin: that run started before then, and the
   * classifier runs one at a time, so every earlier run ended before it and the previous read saw
   * it. It names that run and every later one. Null when the store wrote a classifier epoch since
   * then, which can move every session's answer, or when no such run is found within
   * `revisionFloorRuns` runs of `since`: the writer then reads every member. The writer runs it
   * just before the classifier revision read.
   */
  revisionChanges?(
    cut: ReadCut,
    since: string,
    signal: AbortSignal
  ): Promise<RevisionChange[] | null>;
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
  /**
   * The projects whose Dispatch rows the store shows now, with one public issue per project.
   * Prefer each kept issue while it is visible. Check for a replacement before omitting a
   * kept project. A source without this read shows every project.
   */
  visibleProjects?(kept: readonly VisibleProject[], signal: AbortSignal): Promise<VisibleProject[]>;
  issues(cut: ReadCut, signal: AbortSignal): AsyncIterable<IssueRecord>;
  /**
   * For each issue that a snapshot names, the newest such snapshot and the issue's parent by it:
   * from every snapshot, or after a previous refresh (`previous` and `previousTo` set) from the
   * snapshots among the events that `issues` reads. The writer keeps the newer of its kept and new
   * answers. A source without this read names the newest snapshot of each issue alone, through
   * `issues`.
   */
  issueParents?(cut: ReadCut, signal: AbortSignal): AsyncIterable<IssueParentRecord>;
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
  /**
   * The experiment members of the window, or with `cut.sessions` of the named sessions only: those
   * the transcript rules name, then the pod members that only the span view names.
   * `onSpanCoverage` receives the span read's coverage, which is always partial.
   */
  experiments?(
    cut: ReadCut,
    signal: AbortSignal,
    onSessionRow?: (row: SessionRowNote) => void,
    onSpanCoverage?: (coverage: SpanCoverage) => void
  ): AsyncIterable<ExperimentMembership>;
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
  /** A single certified answer at `cut.observedAt`, or null when that cut cannot be proved. */
  issueTimeline?(
    cut: ReadCut,
    previous: IssueTimelineCheckpoint | null,
    signal: AbortSignal
  ): Promise<IssueTimelineRead | null>;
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
   * last membership read when it read every link of the window. With neither, the issue-link line
   * says the rejected links and the hosts of links are unknown.
   */
  coverage(cut: ReadCut, signal: AbortSignal, links?: LinkCoverage): Promise<CoverageRecord[]>;
  /**
   * The transcript span of each session at the cut. A session whose row at the cut a later batch
   * replaced takes its newest row clipped to the cut, and one with no committed row has no span;
   * `onSessionRow` names each.
   */
  transcriptSpans?(
    cut: ReadCut,
    signal: AbortSignal,
    onSessionRow?: (note: SessionRowNote) => void
  ): AsyncIterable<TranscriptSpan>;
  /**
   * Of `cut.sessions`, those a row of a batch the cut committed proves at the cut. A session with no
   * row of a committed batch that a committed batch names is not shown and its existence is
   * unknown: `onSessionRow` names it. A session the store never showed at the cut is neither.
   */
  visibleSessions?(
    cut: ReadCut,
    signal: AbortSignal,
    onSessionRow?: (note: SessionRowNote) => void
  ): AsyncIterable<SessionKey>;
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
