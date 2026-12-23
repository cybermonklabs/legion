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

export type Evidence = "title" | "folder" | "parent" | "claim";

export interface SessionKey {
  host: string;
  sessionId: string;
}

export interface IntervalRevision extends SessionKey {
  revision: string;
  certified?: boolean;
}

export interface MembershipRecord extends SessionKey {
  issueKey: string;
  title: string | null;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: Evidence[];
}

export interface ActivityRecord extends SessionKey {
  at: number;
  count: number;
}

export interface IntervalRecord extends SessionKey {
  from: number;
  to: number;
  state: string;
  classifier: string;
  revision?: string;
}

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
  sessionCertification?: true;
  changedSessions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<SessionKey>;
  intervalRevisions?(cut: ReadCut, signal: AbortSignal): AsyncIterable<IntervalRevision>;
  issues(cut: ReadCut, signal: AbortSignal): AsyncIterable<IssueRecord>;
  memberships(cut: ReadCut, signal: AbortSignal): AsyncIterable<MembershipRecord>;
  activity(cut: ReadCut, signal: AbortSignal): AsyncIterable<ActivityRecord>;
  intervals(cut: ReadCut, signal: AbortSignal): AsyncIterable<IntervalRecord>;
  markers(cut: ReadCut, signal: AbortSignal): AsyncIterable<MarkerRecord>;
  coverage(cut: ReadCut, signal: AbortSignal): Promise<CoverageRecord[]>;
  transcriptSpans?(cut: ReadCut, signal: AbortSignal): AsyncIterable<TranscriptSpan>;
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
