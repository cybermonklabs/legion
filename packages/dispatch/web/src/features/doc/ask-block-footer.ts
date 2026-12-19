/**
 * What a decision block draws under and above its question, decided once from the ask row, the
 * block's own facts and what the surface lets the reader do. The placed card (`AskBlockCard`)
 * and the Inbox's early form of a decision both draw what this answers (`AskBlockFooter.tsx`), so
 * neither holds a copy of the rule.
 */

import type { ReactNode } from "react";

import type { Ask } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { AskBlockFacts } from "./typed-block-drawing";

/** The one thing the footer draws. */
export type AskBlockFooterChoice =
  /** The block cannot be answered as written. */
  | { readonly kind: "malformed"; readonly reason: string }
  /** The shared ask card, which answers and replies in place. */
  | { readonly ask: Ask; readonly kind: "card" }
  /** The resolution record a closed owner's withdrawal wrote on the ask's row. */
  | { readonly ask: Ask; readonly kind: "resolution" }
  /** What the block's own attributes record, with nothing to answer. */
  | { readonly kind: "record" };

export interface AskBlockFooterInput {
  /** The indexed ask row for the block, once the server has created it. */
  readonly ask: Ask | undefined;
  readonly facts: Pick<AskBlockFacts, "malformedReason" | "state">;
  /** Nothing on the surface may be answered: a version, a closed owner, a read-only admission. */
  readonly readOnly: boolean;
  /** Whether a resolved block over a resolved row shows the row's record: the current document of
   *  a closed issue, whose close withdrew the ask. */
  readonly rowResolution: boolean;
}

/** What a placed block reads of itself: the facts, the surface's limits and the ask row its own
 *  footer would be chosen from. */
export interface PlacedAskBlock {
  /** The block's indexed ask row, from its owner's ask list, once that list holds one; absent
   *  where no placed block reads it, as for the Inbox's early form of a decision. */
  readonly ask?: Ask;
  readonly facts: AskBlockFacts;
  readonly readOnly: boolean;
  readonly rowResolution: boolean;
}

/** A footer drawn elsewhere that the placed card draws in its block in place of its own, told
 *  each time the card draws what the block reads and handed the footer the card would draw
 *  itself, which the host draws there once the Inbox no longer has the decision selected. */
export interface AskBlockFooterHost {
  readonly host: ReactNode;
  readonly onPlaced: (block: PlacedAskBlock, own: ReactNode) => void;
}

/** Whether a placed block reads as it did: its ask row by identity, which its owner's list keeps
 *  while the row is unchanged, and the facts the card derives anew at each draw by value. */
export function samePlacedBlock(a: PlacedAskBlock, b: PlacedAskBlock): boolean {
  return (
    a.ask === b.ask &&
    a.readOnly === b.readOnly &&
    a.rowResolution === b.rowResolution &&
    JSON.stringify(a.facts) === JSON.stringify(b.facts)
  );
}

/** The order writes move an ask's state in. An issue's reopen moves a withdrawn ask back to open,
 *  which reads as older here, so a read that saw the withdrawal stands until its own refresh. */
const STATE_ORDER: Record<Ask["state"], number> = { open: 0, answered: 1, resolved: 2 };

/** Whether `row` is no earlier than `read`, where null, a time never written, is the oldest. */
function noEarlier(row: string | null, read: string | null): boolean {
  return read === null || (row !== null && compareTimestamps(row, read) >= 0);
}

/** Whether `row`, a list's row of the ask `read` also reads, is at least as new as `read` in each
 *  field a write to the ask moves: its parts' revision, its last edit, its last hand-on and its
 *  state. A reply moves none of them: whose turn it is comes from the reply, read with the row. */
export function askRowAsNew(row: Ask, read: Ask): boolean {
  return (
    (row.revision ?? 0) >= (read.revision ?? 0) &&
    noEarlier(row.edited_at, read.edited_at) &&
    noEarlier(row.asked_of_at, read.asked_of_at) &&
    STATE_ORDER[row.state] >= STATE_ORDER[read.state]
  );
}

export function askBlockFooterChoice({
  ask,
  facts,
  readOnly,
  rowResolution,
}: AskBlockFooterInput): AskBlockFooterChoice {
  if (facts.malformedReason !== undefined) {
    return { kind: "malformed", reason: facts.malformedReason };
  }
  if (!readOnly && ask !== undefined) {
    return { ask, kind: "card" };
  }
  if (rowResolution && facts.state === "resolved" && ask?.state === "resolved") {
    return { ask, kind: "resolution" };
  }
  return { kind: "record" };
}

/** What the block's header says beside its type and urgency. */
export interface AskBlockHeaderChoice {
  /** Who answered the block and when, where no card in the footer says so. */
  readonly answered: { readonly at: string | undefined; readonly by: string } | undefined;
  /** The footer draws a card that names who asked and how it ended, so the header does not. */
  readonly carded: boolean;
  /** A copy's source, named for a block with no ask of its own. */
  readonly copiedFrom: AskBlockFacts["copiedFrom"];
  readonly malformedReason: string | undefined;
}

export function askBlockHeaderChoice(
  footer: AskBlockFooterChoice,
  facts: AskBlockFacts,
  ask: Ask | undefined
): AskBlockHeaderChoice {
  const carded = footer.kind === "card" || footer.kind === "resolution";
  const malformed = footer.kind === "malformed";
  return {
    answered:
      !carded && facts.state === "answered"
        ? { at: facts.answeredAt, by: facts.answeredBy }
        : undefined,
    carded,
    copiedFrom: ask === undefined && !malformed ? facts.copiedFrom : undefined,
    malformedReason: malformed ? footer.reason : undefined,
  };
}
