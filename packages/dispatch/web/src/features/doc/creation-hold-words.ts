/**
 * What the page says of the creation hold, in a module of words alone: the status corner's line
 * while the editor declines a document's first list (`CreationHoldLine.tsx`), and the words of an
 * edit a refusal kept because creation was held (`connection.ts`, `kept-edits/kept-rows.ts`). A
 * browser spec reads them too, and its loader then loads neither the component nor its store.
 */

import {
  type CreationHoldDaemon,
  type CreationHoldShown,
  GATE_BLOCKS_FROM_DISPATCH_CONTRACT,
} from "@legion/contracts/dispatch-api-limits";
import type { CreationState } from "@legion/proof-editor/transport";

/** A creation state that holds creation: every one but `allowed`. */
export type HoldingState = Exclude<CreationState, { readonly state: "allowed" }>;

/** A creation hold a refusal named: every tagged form but `allowed`. */
export type HoldingShown = Exclude<CreationHoldShown, { readonly state: "allowed" }>;

const TYPED_BLOCK_LISTS = "Lists in requirements, checks, plan tasks and readings";
const KEPT_AS_TEXT = "Your text is kept as plain text.";
const ROLLING = "Dispatch is still rolling out an update.";
const UNREAD = "Dispatch could not check whether lists can be made yet.";
const HIDDEN = "A Legion daemon of a project you can't see is not ready for lists yet.";

/** What holds creation of `daemon`, as the line says it. A daemon with no record and one whose
 *  request carried no contract header are one cause, which names no number. */
function daemonSentence({ project, cause, declared }: CreationHoldDaemon): string {
  switch (cause) {
    case "none":
      return `${project}'s Legion daemon has not told Dispatch that it reads lists.`;
    case "below":
      return `${project}'s Legion daemon reads up to contract ${declared}, and lists need ${GATE_BLOCKS_FROM_DISPATCH_CONTRACT}.`;
    case "lapsed":
      return `${project}'s Legion daemon has made no request for more than 10 minutes.`;
  }
}

/**
 * The status corner's line while the editor declines a document's first list under `state`: what
 * holds creation, each cause it names, and that the person's text is kept. A held word that names
 * no cause says what an unread one does, since the page cannot tell what holds it.
 */
export function creationHoldWords(state: HoldingState): string {
  switch (state.state) {
    case "none":
      return `${TYPED_BLOCK_LISTS} wait until Dispatch connects. ${KEPT_AS_TEXT}`;
    case "unread":
      return `${UNREAD} ${KEPT_AS_TEXT}`;
    case "held": {
      const named = [...state.daemons.map(daemonSentence), ...(state.hidden ? [HIDDEN] : [])];
      if (state.roll && named.length === 0) {
        return `${ROLLING} ${TYPED_BLOCK_LISTS} wait until it finishes; your text is kept as plain text.`;
      }
      if (!state.roll && named.length === 0) {
        return `${UNREAD} ${KEPT_AS_TEXT}`;
      }
      return [...(state.roll ? [ROLLING] : []), ...named, KEPT_AS_TEXT].join(" ");
    }
  }
}

/** What lists wait for while `daemon` holds creation. */
function daemonAwaited({ project, cause }: CreationHoldDaemon): string {
  switch (cause) {
    case "none":
      return `${project}'s Legion daemon tells Dispatch that it reads lists`;
    case "below":
      return `${project}'s Legion daemon reads contract ${GATE_BLOCKS_FROM_DISPATCH_CONTRACT}`;
    case "lapsed":
      return `${project}'s Legion daemon makes a request again`;
  }
}

/** `parts` as one phrase: "a", "a and b", "a, b and c". */
function andList(parts: readonly string[]): string {
  return parts.length < 2
    ? (parts[0] ?? "")
    : `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}`;
}

/**
 * The words of an edit a refusal kept because creation was held, `held` being what the refusal
 * named: what lists wait for, that the edit is not sent once that changes, and that the person
 * makes the list again then. The page says them in the refusal's notice and over the kept row, in
 * place of the words that the document does not take the content.
 */
export function heldEditWords(held: HoldingShown): string {
  const awaited =
    held.state === "held"
      ? [
          ...(held.roll ? ["Dispatch finishes rolling out an update"] : []),
          ...held.daemons.map(daemonAwaited),
          ...(held.hidden ? ["a Legion daemon of a project you can't see is ready for them"] : []),
        ]
      : [];
  const until =
    awaited.length === 0 ? "Dispatch can check whether they can be made" : andList(awaited);
  return `Not saved: lists wait until ${until}. This edit won't be sent when that changes; make the list again then.`;
}
