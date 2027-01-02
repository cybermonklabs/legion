import type {
  IssueMapCard,
  IssueMapHead,
  IssueMapLane,
  IssueMapOutside,
  IssueMapResponse,
} from "@legion/contracts/dispatch-api-internal";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";

export interface CardWords {
  readonly joins: ReadonlySet<string>;
  readonly lines: readonly string[];
  readonly outside: readonly IssueMapOutside[];
}

function laneCards(lane: IssueMapLane): readonly (IssueMapHead | IssueMapCard)[] {
  return lane.head === null ? (lane.cards ?? []) : [lane.head, ...(lane.cards ?? [])];
}

export function drawnCards(
  answer: IssueMapResponse | undefined
): readonly (IssueMapHead | IssueMapCard)[] {
  return (answer?.lanes ?? []).flatMap(laneCards);
}

function add<T>(into: Map<string, T[]>, key: string, value: T): void {
  const held = into.get(key);
  if (held === undefined) into.set(key, [value]);
  else held.push(value);
}

export function issueMapWords(
  answer: IssueMapResponse | undefined
): ReadonlyMap<string, CardWords> {
  const after = new Map<string, string[]>();
  const unblocks = new Map<string, string[]>();
  for (const arrow of answer?.arrows ?? []) {
    add(after, arrow.to, arrow.from);
    add(unblocks, arrow.from, arrow.to);
  }
  const outside = new Map<string, IssueMapOutside[]>();
  for (const issue of answer?.outside ?? []) {
    for (const key of issue.waited_on_by ?? []) add(outside, key, issue);
  }
  const words = new Map<string, CardWords>();
  for (const card of drawnCards(answer)) {
    const waitsOn = after.get(card.key) ?? [];
    const unblocked = unblocks.get(card.key) ?? [];
    const loop = "group" in card ? (card.group ?? []) : [];
    words.set(card.key, {
      joins: new Set([...waitsOn, ...unblocked]),
      lines: [
        ...(waitsOn.length === 0 ? [] : [`${DISPATCH_NAMES.needs} ${waitsOn.join(", ")}`]),
        ...(unblocked.length === 0 ? [] : [`${DISPATCH_NAMES.needed_by} ${unblocked.join(", ")}`]),
        ...(loop.length === 0 ? [] : [`In a loop with ${loop.join(", ")}`]),
      ],
      outside: outside.get(card.key) ?? [],
    });
  }
  return words;
}

export function waitsOnLead(issue: IssueMapOutside): string {
  return `${DISPATCH_NAMES.needs} ${issue.key} ${issue.title} · `;
}

export function tooManyToDrawLine(cards: number): string {
  return `${cards} issues in two levels: too many to draw.`;
}

export function tooLargeToReadLine(limit: number): string {
  return `The tree holds more than ${limit} issues: too many to read.`;
}
