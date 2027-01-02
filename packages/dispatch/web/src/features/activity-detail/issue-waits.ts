import type {
  IssuePullRequestV2,
  IssueReadV2,
  IssueRow,
  StuckPull,
} from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import type { DesignTone } from "../activity-strip/design-tone";
import { roleName } from "../activity-strip/design-words";
import { type EventWho, eventWho } from "./event-who";
import { type AgentFacts, AT_WORK_MS, atWork } from "./issue-facts";

type OpenAsk = NonNullable<IssueReadV2["open_asks"]>[number];

export type WaitsIssue = Pick<IssueReadV2, "closed_at" | "key" | "open_asks" | "status">;

export interface Blocker {
  readonly key: string | null;
  readonly status: string | null;
  readonly title: string | null;
}

export interface FailedCheck {
  readonly label: string;
  readonly number: number;
  readonly repo: string;
  readonly since: number | null;
}

export interface Handoff {
  readonly at: number;
  readonly facts: AgentFacts | null;
  readonly how: "claimed" | "handed";
  readonly label: string;
}

export type WaitsRule =
  | { readonly kind: "done"; readonly closedAt: number | null }
  | { readonly kind: "ask"; readonly asks: readonly OpenAsk[] }
  | { readonly kind: "blocker"; readonly blockers: readonly Blocker[] }
  | {
      readonly at: number;
      readonly kind: "comment";
      readonly by: EventWho;
      readonly subagents: boolean;
      readonly working: readonly AgentFacts[];
    }
  | {
      readonly kind: "working";
      readonly last: number;
      readonly subagents: boolean;
      readonly working: readonly AgentFacts[];
    }
  | { readonly kind: "review"; readonly since: number | null; readonly status: string }
  | {
      readonly handed: Handoff | null;
      readonly kind: "stepless";
      readonly lastStep: number;
      readonly wrote: { readonly at: number; readonly who: EventWho } | null;
    }
  | { readonly at: number; readonly kind: "writing"; readonly writers: readonly EventWho[] }
  | { readonly kind: "none"; readonly lastEvent: number | null };

export interface WaitsInput {
  readonly blockers: readonly Blocker[];
  readonly events: readonly DispatchEvent[];
  readonly facts: readonly AgentFacts[];
  readonly issue: WaitsIssue;
  readonly names: ReadonlyMap<string, string>;
  readonly now: number;
  readonly subagentsLastStep: number | null;
  readonly visible: (event: DispatchEvent) => boolean;
}

const REVIEW_STATUSES = new Set(["testing", "needs_review"]);

function ownEvent(event: DispatchEvent, key: string): boolean {
  return event.issue_key === null || event.issue_key === key;
}

function statusSince(events: readonly DispatchEvent[], key: string, status: string): number | null {
  const moved = events.find(
    (event) =>
      event.type === "issue.updated" &&
      ownEvent(event, key) &&
      event.payload.changed?.includes("status") === true &&
      event.payload.status === status
  );
  return moved === undefined ? null : Date.parse(moved.created_at);
}

function newestHandoff(input: WaitsInput): Handoff | null {
  const { events, facts, issue, names } = input;
  for (const event of events) {
    if (event.type !== "issue.role_holders_changed" || event.payload.key !== issue.key) continue;
    const before = new Set(
      event.payload.previous_holders.map((holder) => `${holder.role}/${holder.session}`)
    );
    const added = event.payload.holders.find(
      (holder) => !before.has(`${holder.role}/${holder.session}`)
    );
    if (added === undefined) continue;
    const agent = facts.find((one) => one.agent.session_id === added.session) ?? null;
    return {
      at: Date.parse(event.created_at),
      facts: agent,
      how: "handed",
      label: agent?.name ?? names.get(added.session) ?? roleName(added.role),
    };
  }
  let claimed: Handoff | null = null;
  for (const one of facts) {
    const at = one.agent.claimed_at === null ? Number.NaN : Date.parse(one.agent.claimed_at);
    if (!Number.isNaN(at) && (claimed === null || at > claimed.at)) {
      claimed = { at, facts: one, how: "claimed", label: one.name };
    }
  }
  return claimed;
}

function agentWriter(event: DispatchEvent, names: ReadonlyMap<string, string>): EventWho | null {
  const who = eventWho(event.actor, names);
  return who.kind === "agent" || who.kind === "other" ? who : null;
}

function earlyRule(issue: WaitsIssue, blockers: readonly Blocker[]): WaitsRule | null {
  if (issue.status === "done") {
    return {
      closedAt: issue.closed_at === null ? null : Date.parse(issue.closed_at),
      kind: "done",
    };
  }
  const asks = (issue.open_asks ?? [])
    .filter((ask) => ask.waiting_on !== "agent")
    .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));
  if (asks.length > 0) return { asks, kind: "ask" };
  if (blockers.length > 0) return { blockers, kind: "blocker" };
  return null;
}

export interface HeadInput extends Omit<WaitsInput, "events" | "facts"> {
  readonly events: readonly DispatchEvent[] | null;
  readonly facts: readonly AgentFacts[] | null;
}

export function headRule(input: HeadInput): WaitsRule | null {
  const early = earlyRule(input.issue, input.blockers);
  if (early !== null) return early;
  const { events, facts } = input;
  return events === null || facts === null ? null : waitsRule({ ...input, events, facts });
}

export function waitsRule(input: WaitsInput): WaitsRule {
  const { events, facts, issue, names, now } = input;
  const early = earlyRule(issue, input.blockers);
  if (early !== null) return early;
  const shown = events.filter(input.visible);
  const newest = shown[0];
  const working = facts.filter((one) => atWork(one, now));
  const subagents = input.subagentsLastStep !== null && now - input.subagentsLastStep < AT_WORK_MS;
  if (newest !== undefined && newest.type === "comment.created" && newest.actor.kind === "user") {
    return {
      at: Date.parse(newest.created_at),
      by: eventWho(newest.actor, names),
      kind: "comment",
      subagents,
      working,
    };
  }
  if (working.length > 0 || subagents) {
    const lasts = [
      ...working.map((one) => one.last ?? 0),
      ...(subagents && input.subagentsLastStep !== null ? [input.subagentsLastStep] : []),
    ];
    return {
      kind: "working",
      last: lasts.length > 0 ? Math.max(...lasts) : now,
      subagents,
      working,
    };
  }
  if (REVIEW_STATUSES.has(issue.status)) {
    return {
      kind: "review",
      since: statusSince(events, issue.key, issue.status),
      status: issue.status,
    };
  }
  const steps = [
    ...facts.map((one) => one.last).filter((last): last is number => last !== null),
    ...(input.subagentsLastStep === null ? [] : [input.subagentsLastStep]),
  ];
  if (steps.length > 0) {
    const lastStep = Math.max(...steps);
    const wroteEvent = shown.find(
      (event) => Date.parse(event.created_at) > lastStep && agentWriter(event, names) !== null
    );
    const who = wroteEvent === undefined ? null : agentWriter(wroteEvent, names);
    return {
      handed: newestHandoff(input),
      kind: "stepless",
      lastStep,
      wrote:
        wroteEvent === undefined || who === null
          ? null
          : { at: Date.parse(wroteEvent.created_at), who },
    };
  }
  const writers: EventWho[] = [];
  let wroteAt: number | null = null;
  for (const event of shown) {
    const at = Date.parse(event.created_at);
    if (now - at >= AT_WORK_MS) break;
    const who = agentWriter(event, names);
    if (who === null) continue;
    wroteAt ??= at;
    if (!writers.some((held) => held.label === who.label)) writers.push(who);
  }
  if (writers.length > 0 && wroteAt !== null) {
    return { at: wroteAt, kind: "writing", writers: writers.slice(0, 4) };
  }
  return { kind: "none", lastEvent: newest === undefined ? null : Date.parse(newest.created_at) };
}

export function waitsTone(rule: WaitsRule): DesignTone {
  switch (rule.kind) {
    case "done":
      return "done";
    case "ask":
      return "bad";
    case "comment":
      return rule.working.length > 0 || rule.subagents ? "work" : "still";
    case "working":
    case "writing":
      return "work";
    default:
      return "still";
  }
}

export function issuePulls(items: readonly IssueRow[], issueKey: string): Map<string, StuckPull> {
  const pulls = new Map<string, StuckPull>();
  for (const item of items) {
    for (const pull of item.stuck?.pulls ?? []) {
      if (pull.issues.includes(issueKey)) pulls.set(`${pull.repo}#${pull.number}`, pull);
    }
  }
  return pulls;
}

export function pullChecks(pulls: readonly IssuePullRequestV2[]): FailedCheck[] {
  return pulls
    .filter((pull) => pull.state === "open")
    .flatMap((pull) =>
      pull.failed_checks.map((check) => ({
        label: check.name,
        number: pull.number,
        repo: pull.repo,
        since: check.at === null ? null : Date.parse(check.at),
      }))
    )
    .sort((a, b) => (b.since ?? 0) - (a.since ?? 0));
}

export function failedChecks(pulls: Iterable<StuckPull>): FailedCheck[] {
  return [...pulls]
    .filter((pull) => pull.line.waits_on.kind === "check")
    .map((pull) => ({
      label: pull.line.waits_on.label,
      number: pull.number,
      repo: pull.repo,
      since: pull.line.waits_on.since === null ? null : Date.parse(pull.line.waits_on.since),
    }))
    .sort((a, b) => (b.since ?? 0) - (a.since ?? 0));
}
