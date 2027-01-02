import type {
  IssueTimeline,
  TimelineOutput,
  TimelineOutsideWrites,
} from "@legion/contracts/dispatch-api-v2";
import { type AgentPresence, instant, outputTimes, type Span } from "./timeline-arithmetic";

export const OUTSIDE_WORDS = {
  agents: "Agents",
  facts: (writes: number, spans: number) =>
    `Outside Legion · ${writes} ${writes === 1 ? "write" : "writes"}${spans === 1 ? "" : ` in ${spans} spans`}`,
  in_span: "In this span: ",
  key: "Agent outside Legion",
  left_out: (count: number) =>
    `${count} earlier ${count === 1 ? "span" : "spans"} of agents outside Legion ${count === 1 ? "is" : "are"} left out.`,
  more_spans: (count: number) => `${count} earlier ${count === 1 ? "span" : "spans"}`,
  span: (writes: number, from: string, to: string) =>
    `${writes} ${writes === 1 ? "write" : "writes"}, ${from === to ? from : `${from} to ${to}`}`,
  spans_all: "Writes:",
  strip: (most: number, open: number | undefined, hours: string | undefined, atLeast: boolean) => {
    const bound = atLeast ? "at least " : "";
    const now = open === undefined ? "" : `, ${bound}${open} now`;
    const ran = hours === undefined ? "" : `, ${bound}${hours} of Legion's running time in all`;
    return `Agents: ${atLeast ? "at least" : "up to"} ${most} at once${now}${ran}. The grey part is the writes of agents outside Legion.`;
  },
  unread: "The writes of agents outside Legion could not be read.",
} as const;

export interface OutsideSpan extends Span {
  readonly writes: number;
}

/** A session that Legion did not launch and that wrote on the issue: one row of the timeline. */
export interface OutsideAgent {
  readonly key: string;
  readonly outside: true;
  readonly session: string;
  readonly spans: readonly OutsideSpan[];
  readonly title: string | undefined;
}

function spanOf(write: { readonly from: string; readonly to: string }): Span | undefined {
  const from = instant(write.from);
  const to = instant(write.to);
  return from === undefined || to === undefined ? undefined : { from, to: Math.max(from, to) };
}

export function outsideAgents(
  writes: readonly TimelineOutsideWrites[] | null
): readonly OutsideAgent[] {
  const bySession = new Map<string, { spans: OutsideSpan[]; title: string | undefined }>();
  for (const write of writes ?? []) {
    const span = spanOf(write);
    if (span === undefined) continue;
    const held = bySession.get(write.session_id) ?? { spans: [], title: undefined };
    held.spans.push({ ...span, writes: write.writes });
    held.title = write.title ?? held.title;
    bySession.set(write.session_id, held);
  }
  return [...bySession]
    .map(([session, { spans, title }]) => ({
      key: `+outside ${session}`,
      outside: true as const,
      session,
      spans: spans.sort((one, other) => one.from - other.from),
      title,
    }))
    .sort((one, other) => (one.spans[0]?.from ?? 0) - (other.spans[0]?.from ?? 0));
}

export function outsideTimes(agents: readonly OutsideAgent[]): readonly number[] {
  return agents.flatMap((agent) => agent.spans.flatMap((span) => [span.from, span.to]));
}

/**
 * The earliest moment of the spans the strip counts. The window starts from its times' earliest,
 * and the read can hold 200,000 spans of the issues under it: too many to spread into `Math.min`.
 */
export function outsideFirst(presence: readonly AgentPresence[]): readonly number[] {
  let first: number | undefined;
  for (const { span } of presence) if (first === undefined || span.from < first) first = span.from;
  return first === undefined ? [] : [first];
}

export function outputsIn(
  span: Span,
  outputs: readonly TimelineOutput[]
): readonly TimelineOutput[] {
  return outputs.filter((output) =>
    outputTimes(output).some((at) => at >= span.from && at <= span.to)
  );
}

/**
 * Every outside span the read holds, as the agents at once count them: the issue's, its
 * children's and the folded ones.
 */
export function outsidePresence(read: IssueTimeline): readonly AgentPresence[] {
  return [
    ...(read.outside_writes ?? []),
    ...read.child_issues.flatMap((child) => child.outside_writes ?? []),
    ...(read.folded_outside_writes ?? []),
  ].flatMap((write) => {
    const span = spanOf(write);
    return span === undefined ? [] : [{ session: write.session_id, span }];
  });
}

function outsideUnread(read: IssueTimeline): boolean {
  return (
    read.outside_writes === null ||
    (read.child_issues.length > 0 && read.folded_outside_writes === null)
  );
}

export function outsideLeftOut(read: IssueTimeline): boolean {
  return (
    outsideUnread(read) ||
    (read.omitted_outside_writes ?? 0) > 0 ||
    (read.omitted_folded_outside_writes ?? 0) > 0 ||
    read.child_issues.some((child) => (child.omitted_outside_writes ?? 0) > 0)
  );
}

/** The counts line's words for what the read left out of the issue's own outside writes. */
export function outsideLines(read: IssueTimeline): readonly string[] {
  if (outsideUnread(read)) return [OUTSIDE_WORDS.unread];
  const omitted = read.omitted_outside_writes ?? 0;
  return omitted > 0 ? [OUTSIDE_WORDS.left_out(omitted)] : [];
}
