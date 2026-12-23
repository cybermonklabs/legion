import type { SessionTie, TimeWindow, Tree } from "./types";

export type ActivityPhase = "model" | "tool" | "waiting";
export type Span = [from: number, to: number, phase: ActivityPhase];
export type MarkerSource = "dispatch" | "legion" | "github" | "compaction";

export interface TimelineMarker {
  id: string;
  at: number;
  issueKey: string;
  source: MarkerSource;
  label: string;
  detail: string;
  link: string;
  pull?: { repo: string; number: string };
}

export interface TimelineSession {
  id: string;
  host: string;
  label: string;
  parentId: string | null;
  tie: SessionTie;
  spans: Span[];
  markers: TimelineMarker[];
  link: string;
}

export interface TimelineData {
  tree: Tree;
  window: TimeWindow;
  readAt: string;
  sessions: TimelineSession[];
  markers: TimelineMarker[];
}

export interface TimelineLead {
  id: string;
  host: string;
  issueKey: string;
  label: string;
  at: number;
  link: string;
}

export interface TimelineLeadPage {
  leads: TimelineLead[];
  next: number | null;
}

export interface TranscriptEntry {
  id: string;
  at: number;
  kind: string;
  text: string;
  link: string;
}

export interface TranscriptPage {
  entries: TranscriptEntry[];
  next: number | null;
}
