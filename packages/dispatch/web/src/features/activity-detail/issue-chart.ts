import type { IssueSessions, SubagentSum } from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import type { ChartMark, ChartRow, ChartState, CountBucket } from "../activity-strip/chart-model";
import { figureWords, hoursFigure, pluralWords, whenWords } from "../activity-strip/design-words";
import { activitySessionAddress, type DetailScope } from "./detail-address";
import type { LogWords } from "./event-log-model";
import { type EventWho, eventWho } from "./event-who";
import {
  type AgentFacts,
  agentState,
  compactionTimes,
  countBuckets,
  peopleMark,
  subagentState,
  workBuckets,
  workSplit,
} from "./issue-facts";

export interface IssueChartInput {
  readonly events: readonly DispatchEvent[];
  readonly facts: readonly AgentFacts[];
  readonly first: number;
  readonly issueKey: string;
  readonly names: ReadonlyMap<string, string>;
  readonly now: number;
  readonly scope: DetailScope;
  readonly sessions: IssueSessions;
  readonly words: (event: DispatchEvent) => LogWords | null;
}

function peopleRow(input: IssueChartInput): ChartRow {
  const marks: ChartMark[] = [];
  let people = 0;
  let questions = 0;
  let merged = 0;
  for (const event of input.events) {
    const at = Date.parse(event.created_at);
    if (at < input.first) continue;
    const words = input.words(event);
    if (words === null && event.type !== "pull_request.finalized") continue;
    const mark = peopleMark(event, words?.text ?? "merged");
    if (mark === null) continue;
    marks.push(mark);
    if (event.actor.kind === "user") people += 1;
    if (mark.kind === "question") questions += 1;
    if (mark.kind === "merged") merged += 1;
  }
  const state = [
    people > 0 ? pluralWords(people, "person event") : null,
    questions > 0 ? pluralWords(questions, "question") : null,
    merged > 0 ? `${figureWords(merged)} merged` : null,
  ]
    .filter((part): part is string => part !== null)
    .join(" · ");
  return {
    id: "people",
    kind: "marks",
    label: { text: "people" },
    marks,
    state: { text: state === "" ? "none in this window" : state, tone: "plain" },
  };
}

function workHours(time: AgentFacts["agent"]["time_by_part"]): string | null {
  if (time === null) return null;
  const split = workSplit(time);
  return split.work > 0 ? hoursFigure(split.work) : null;
}

function sumCounts(sums: readonly (SubagentSum | null)[], bucketMs: number): CountBucket[][] {
  return sums.map((sum) => (sum === null ? [] : countBuckets(sum.activity, bucketMs)));
}

function subagentRow(
  id: string,
  sum: SubagentSum,
  counts: readonly CountBucket[],
  cap: number,
  now: number,
  other: boolean
): ChartRow {
  return {
    cap,
    counts,
    hours: workHours(sum.time_by_part),
    id,
    kind: "subagents",
    label: other
      ? {
          compactions: sum.compactions,
          count: figureWords(sum.count),
          strong: true,
          text: "other subagents",
        }
      : {
          compactions: sum.compactions,
          text: `${figureWords(sum.count)} ${sum.count === 1 ? "subagent" : "subagents"}`,
          title: Object.entries(sum.by_name)
            .map(([name, count]) => `${name} ${count}`)
            .join(", "),
        },
    size: other ? "big" : "kid",
    state: subagentState(counts, now),
  };
}

interface EventAgent {
  readonly at: number;
  readonly marks: ChartMark[];
  readonly who: EventWho;
}

function eventAgents(input: IssueChartInput): EventAgent[] {
  const known = new Set(input.sessions.items.map((agent) => agent.session_id));
  const found = new Map<string, EventAgent>();
  for (const event of input.events) {
    const at = Date.parse(event.created_at);
    if (at < input.first || event.actor.kind !== "session" || known.has(event.actor.id)) continue;
    const who = eventWho(event.actor, input.names);
    if (who.kind !== "agent" && who.kind !== "other") continue;
    const words = input.words(event);
    if (words === null) continue;
    const held = found.get(event.actor.id) ?? { at, marks: [], who };
    held.marks.push({
      at,
      kind: "wrote",
      title: `${who.label} ${whenWords(at, input.now)}: ${words.text.slice(0, 120)}`,
    });
    found.set(event.actor.id, held);
  }
  return [...found.values()].sort((a, b) => b.at - a.at);
}

function eventAgentRows(input: IssueChartInput): ChartRow[] {
  const agents = eventAgents(input);
  if (agents.length === 0) return [];
  if (agents.length <= 2) {
    return agents.map((agent) => ({
      id: `wrote-${agent.who.session ?? agent.who.label}`,
      kind: "marks",
      label: {
        text: agent.who.label,
        title: agent.who.title,
        ...(agent.who.session === null
          ? {}
          : { to: activitySessionAddress(agent.who.session, input.scope, input.issueKey) }),
      },
      marks: agent.marks,
      state: {
        text: `no agent data · last wrote ${whenWords(agent.at, input.now)}`,
        tone: "muted",
      },
    }));
  }
  const labels = [...new Set(agents.map((agent) => agent.who.label))];
  const newest = agents[0];
  return [
    {
      id: "wrote-others",
      kind: "marks",
      label: { count: figureWords(agents.length), text: "other agents" },
      marks: agents.flatMap((agent) => agent.marks),
      state: {
        text: `no agent data · last wrote ${newest === undefined ? "" : whenWords(newest.at, input.now)} · ${labels.slice(0, 3).join(", ")}${labels.length > 3 ? "…" : ""}`,
        tone: "muted",
      },
    },
  ];
}

function spanlessState(input: IssueChartInput, one: AgentFacts): ChartState | null {
  if (one.agent.time_by_part !== null || one.last !== null) return null;
  const wrote = input.events.find(
    (event) =>
      event.actor.kind === "session" &&
      event.actor.id === one.agent.session_id &&
      input.words(event) !== null
  );
  if (wrote === undefined) return null;
  const words = `no agent data · last wrote ${whenWords(Date.parse(wrote.created_at), input.now)}`;
  return one.open ? { text: `open · ${words}`, tone: "still" } : { text: words, tone: "muted" };
}

export function issueChartRows(input: IssueChartInput): ChartRow[] {
  const { facts, now, scope, sessions } = input;
  const sums = facts.map((one) => one.agent.subagents);
  const other = sessions.subagents_parent_unknown;
  const counts = sumCounts(sums, sessions.bucket_ms);
  const otherCounts = other === null ? [] : countBuckets(other.activity, sessions.bucket_ms);
  const cap = Math.max(1, ...[...counts, otherCounts].flat().map((bucket) => bucket.count));
  const rows: ChartRow[] = [peopleRow(input)];
  facts.forEach((one, index) => {
    const { agent } = one;
    rows.push({
      compactions: compactionTimes(agent.compactions),
      hours: workHours(agent.time_by_part),
      id: agent.session_id,
      kind: "agent",
      label: {
        compactions: agent.compactions.length,
        text: one.name,
        title: agent.title ?? one.name,
        to: activitySessionAddress(
          agent.session_id,
          { ...scope, cut: sessions.observed_at },
          input.issueKey
        ),
      },
      open:
        one.start === null
          ? null
          : { from: one.start, to: one.open ? null : (one.stop ?? one.last) },
      size: "normal",
      stages: one.results,
      state: spanlessState(input, one) ?? agentState(one, now),
      stop: one.stop === null ? null : { at: one.stop, failed: one.failed },
      work: workBuckets(agent.activity, sessions.bucket_ms),
    });
    const sum = agent.subagents;
    if (sum !== null && sum.count > 0) {
      rows.push(
        subagentRow(`${agent.session_id}-subagents`, sum, counts[index] ?? [], cap, now, false)
      );
    }
  });
  if (other !== null && other.count > 0) {
    rows.push(subagentRow("subagents-parent-unknown", other, otherCounts, cap, now, true));
  }
  return [...rows, ...eventAgentRows(input)];
}
