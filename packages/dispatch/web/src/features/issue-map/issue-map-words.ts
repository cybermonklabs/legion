/**
 * What a card of the issue map says about its links, in words. The map draws
 * arrows only from `lg` up, and an arrow is a shape no screen reader reads, so every wait and
 * every unblock is also a line of text on the card itself, at each width.
 *
 * Pure: it takes the answer the map read and gives the words each card draws, with the cards its
 * own arrows join, which is what pointing at it marks. It reads and draws nothing.
 */
import type {
  IssueMapCard,
  IssueMapHead,
  IssueMapLane,
  IssueMapOutside,
  IssueMapResponse,
} from "@legion/contracts";

export interface CardWords {
  readonly joins: ReadonlySet<string>;
  readonly lines: readonly string[];
  /** Each issue outside the tree the card waits on, which it names after its lines
   *  (`waitsOnLead`, then the issue's status through the status mark). */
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
        ...(waitsOn.length === 0 ? [] : [`After ${waitsOn.join(", ")}`]),
        ...(unblocked.length === 0 ? [] : [`Unblocks ${unblocked.join(", ")}`]),
        ...(loop.length === 0 ? [] : [`In a loop with ${loop.join(", ")}`]),
      ],
      outside: outside.get(card.key) ?? [],
    });
  }
  return words;
}

export function waitsOnLead(issue: IssueMapOutside): string {
  return `Waits on ${issue.key} ${issue.title} · `;
}

export function tooManyToDrawLine(cards: number): string {
  return `${cards} issues in two levels: too many to draw.`;
}

export function tooLargeToReadLine(limit: number): string {
  return `The tree holds more than ${limit} issues: too many to read.`;
}
