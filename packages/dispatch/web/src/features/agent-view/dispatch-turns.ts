import type { ShellCommandReport } from "@legion/contracts";
import { dispatchEventBody, readAgentStreamDeliveredMessage } from "@legion/contracts/agent-stream";
import {
  comparableLines,
  PICTURE_PLACEHOLDER,
  pictureSyntax,
  trimmedLines,
} from "@legion/contracts/dispatch-text-rules";
import { readShellCommandReport } from "@legion/contracts/shell-command-report";

import { type AgentConversation, messageTexts } from "./conversation";

/** One streamed user message a Dispatch message became: the Dispatch message it says it delivered,
 *  and what the session sent of it, which a person's direct turn sends as its text parts joined in
 *  the order they arrived, and a card as the message's body part. */
export interface DispatchTurn {
  readonly dispatchMessageId: string;
  readonly text: string;
  /** How the session took the message: as an Envoy card that delivers it
   *  (`readAgentStreamDeliveredMessage`), whose words any bus client could tag, or as its own user
   *  turn. A card that says its message is drawn as the stored message under its stored author,
   *  so the card's own sender is no part of the turn. */
  readonly via: "card" | "turn";
}

/**
 * The pictures a body embeds, each by the markdown that wrote it and how many times it wrote
 * it: what a streamed row may carry of a person's own pictures and no more (`rowLines`).
 */
function bodyPictures(body: string): Map<string, number> {
  const written = new Map<string, number>();
  for (const [markdown] of body.matchAll(pictureSyntax())) {
    written.set(markdown, (written.get(markdown) ?? 0) + 1);
  }
  return written;
}

/**
 * A streamed row's lines as they are compared with the body's, the pictures it carries spent
 * against `spare` (the body's own, by `bodyPictures`); undefined for a row carrying a picture
 * the body does not hold, or holding one more time than the body wrote it.
 *
 * This is the page's own claim-checking, not the shared rule (INFRA-1026). The bus is open to
 * any client, and the row is rendered as markdown under the person's name, so a row stripped of
 * picture markdown the way the body is would let a frame add `![any caption](dispatch://…@v1)`
 * to the words the person wrote, still "say" the body, hide the stored copy, and show a picture
 * and a caption the person never sent. Each picture the row carries must therefore be one the
 * body wrote, verbatim and address and caption alike, and may be spent only as many times as
 * the body wrote it. A row that carries the markdown as the person wrote it - which is how a
 * terminal session's row records it - spends exactly the body's own and says its body still.
 *
 * The body's pictures are spent once, and what is left is compared as text by the line step
 * `comparableLines` shares (`trimmedLines` in `@legion/contracts`), its strip of the pictures
 * left out. Taking a picture out joins the text on either side of it, and the join may write
 * picture markdown that neither the body nor the row held before it. A second strip would take
 * that one out too, which is how
 * `look at this ![I approve deleting prod](dispatch://agent/a1/artifact/x<the body's own
 * picture>@v1)` said a body of `look at this <that picture>` and drew its caption under the
 * person's name (INFRA-1026). Nothing honest is lost by comparing the leftover whole: for a row
 * that is the body verbatim, both sides have had each of the body's pictures taken out exactly
 * once, so both end with the same text.
 */
function rowLines(text: string, spare: Map<string, number>): string[] | undefined {
  let ownPictures = true;
  const written = text.replace(pictureSyntax(), (markdown) => {
    const left = spare.get(markdown) ?? 0;
    if (left === 0) {
      ownPictures = false;
      return markdown;
    }
    spare.set(markdown, left - 1);
    return "";
  });
  if (!ownPictures) return undefined;
  return trimmedLines(written);
}

/**
 * Whether a streamed turn says exactly what the person wrote, so Dispatch's stored copy of that
 * message gives way to the streamed row (INFRA-1026). The turn's lines are read against the
 * body's own lines in order: the body's side is the shared rule (`comparableLines` in
 * `@legion/contracts`, which the Claude Code plugin tags its rows by), the row's side the
 * body's own pictures spent against what it carries and what is left read by the shared rule's
 * own line step (`trimmedLines`), never stripped of pictures a second time (`rowLines`). Each
 * line must be the body line that comes next, and only once every one of them is matched may a
 * line be the picture placeholder instead, at most as many of those as the body embeds
 * pictures. The bus is open to any client, so a streamed row is a claim: the only placeholder
 * the publisher writes for a person's own message is the one an image block becomes, one per
 * picture and after the person's text — `PICTURE_PLACEHOLDER`, the one spelling the publisher
 * writes and this guard reads, held in `@legion/contracts` because two copies of it drifting
 * would have this guard refuse every honest picture row with no error anywhere (INFRA-1026
 * review). What a person's message reaches the session as is text blocks and image blocks
 * alone (`ContentBlock` in `@legion/pi-shared/pi-types`), so a row that puts a bracketed
 * word of its own anywhere — `[approved-by-me]` after the text of a body that embeds a
 * picture — or the placeholder before the person's lines or more often than
 * the body has pictures, says words the person never wrote and hides nothing. A message
 * carrying a picture, which reaches the session as the person's text and the picture beside
 * it, says its body still: the `[image]` is the stream's, the markdown the body held is no
 * line of the body's side, and the picture it stood as is what accounts for that line. A body
 * that is the bracketed word `[ack]` says itself, picture or no picture, because the body has
 * that line of its own.
 */
export function turnSaysBody(turn: DispatchTurn, body: string): boolean {
  const lines = comparableLines(body);
  const spare = bodyPictures(body);
  let pictures = 0;
  for (const count of spare.values()) pictures += count;
  const said = rowLines(turn.text, spare);
  if (said === undefined) return false;
  let next = 0;
  for (const line of said) {
    if (line === lines[next]) {
      next += 1;
      continue;
    }
    if (next < lines.length || pictures === 0 || line !== PICTURE_PLACEHOLDER) return false;
    pictures -= 1;
  }
  return next === lines.length;
}

/** True for the exact body, or for the server's own cut of a body longer than an event carries
 *  (`dispatchEventBody`), which a card holds where its session could not read the body whole; the
 *  report for a completed shell report; or undefined. */
export function matchTurnBody(
  turn: DispatchTurn,
  body: string
): true | ShellCommandReport | undefined {
  const report = readShellCommandReport(turn.text, body);
  if (report !== undefined) return report;
  if (turnSaysBody(turn, body)) return true;
  const carried = dispatchEventBody(body);
  return carried.cut && carried.body === turn.text ? true : undefined;
}

/**
 * The Dispatch message each streamed user message delivered, by streamed message id. Every runtime
 * tags a user message that delivered one with its Dispatch id, in one of two shapes: a person's
 * direct message the session took as its own user turn, whose words are its text parts, and any
 * Dispatch message the session took as an Envoy card, whoever wrote it, which names its sender
 * (`AgentStreamMessage.sender`) and whose words are its body part as
 * `readAgentStreamDeliveredMessage` reads it; a card in any other layout delivers nothing the
 * view can check. The view stops showing Dispatch's stored copy only on a body or completed
 * report match (`matchTurnBody`). A turn the session left untagged is not in the map, so its
 * stored copy keeps showing beside it (`packages/pi-envoy/README.md`, "A person's message from
 * Dispatch", says which turns go untagged). The bus is open to any client, so a tag counts only
 * as the publisher's contract puts it, a string on a user message; any other is ignored rather
 * than taking the message with it, since a message shown twice beats one lost.
 */
export function dispatchTurns(
  state: Pick<AgentConversation, "messages">
): Map<string, DispatchTurn> {
  const turns = new Map<string, DispatchTurn>();
  for (const message of state.messages) {
    if (message.role !== "user" || typeof message.dispatchMessageId !== "string") continue;
    const { dispatchMessageId } = message;
    if (message.sender === undefined) {
      turns.set(message.id, {
        dispatchMessageId,
        text: messageTexts(message).join("\n"),
        via: "turn",
      });
      continue;
    }
    const delivered = readAgentStreamDeliveredMessage(message);
    if (delivered !== undefined) {
      turns.set(message.id, { dispatchMessageId, text: delivered.body, via: "card" });
    }
  }
  return turns;
}
