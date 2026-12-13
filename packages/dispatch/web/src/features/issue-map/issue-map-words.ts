/**
 * What a card of the issue map says about its links, in words. The map draws
 * arrows only from `lg` up, and an arrow is a shape no screen reader reads, so every wait and
 * every unblock is also a line of text on the card itself, at each width.
 *
 * Pure: it takes the answer the map read and gives the words each card draws, with the cards its
 * own arrows join, which is what pointing at it marks. It reads and draws nothing.
 */
import type { IssueMapCard, IssueMapHead, IssueMapLane, IssueMapResponse } from "@legion/contracts";

/** An issue outside the tree that a card waits on: the card names it "Waits on <key> <title> ·
 *  <status>", and draws its status through the status mark. */
export interface OutsideWait {
  readonly key: string;
  readonly title: string;
  readonly status: string;
}

/** What one card says about its links, and what it marks with itself. */
export interface CardWords {
  /** Every other card an arrow of this card joins, in either direction: pointing at the card
   *  marks these with it, and the arrows between them. */
  readonly joins: ReadonlySet<string>;
  /** The lines the card draws under its facts, in order: what it waits on, what waits on it and
   *  its loop. */
  readonly lines: readonly string[];
  /** Each issue outside the tree the card waits on, which it names after its lines. */
  readonly outside: readonly OutsideWait[];
}

function laneCards(lane: IssueMapLane): readonly (IssueMapHead | IssueMapCard)[] {
  return lane.head === null ? (lane.cards ?? []) : [lane.head, ...(lane.cards ?? [])];
}

/** Every card the answer draws, lane by lane, each lane's head first. */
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

/**
 * The words of every card the answer draws, by key. An arrow runs from a card to the card that
 * waits on it, so the arrows into a card are what it waits on ("After") and the arrows
 * out of it are what waits on it ("Unblocks"). A card of a loop names the rest of its group,
 * which the server sorted; the keys of its arrows keep the order the server sent them in.
 */
export function issueMapWords(
  answer: IssueMapResponse | undefined
): ReadonlyMap<string, CardWords> {
  const after = new Map<string, string[]>();
  const unblocks = new Map<string, string[]>();
  for (const arrow of answer?.arrows ?? []) {
    add(after, arrow.to, arrow.from);
    add(unblocks, arrow.from, arrow.to);
  }
  const outside = new Map<string, OutsideWait[]>();
  for (const issue of answer?.outside ?? []) {
    const wait = { key: issue.key, title: issue.title, status: issue.status };
    for (const key of issue.waited_on_by ?? []) add(outside, key, wait);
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

/** The line the map draws in place of a tree holding more cards than it draws. */
export function tooManyToDrawLine(cards: number): string {
  return `${cards} issues in two levels: too many to draw.`;
}

/** The line the map draws where the walk of the tree passed its bound. */
export function tooLargeToReadLine(limit: number): string {
  return `The tree holds more than ${limit} issues: too many to read.`;
}
