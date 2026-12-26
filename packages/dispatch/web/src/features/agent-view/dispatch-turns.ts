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

export interface DispatchTurn {
  readonly dispatchMessageId: string;
  readonly text: string;
  readonly via: "card" | "turn";
}

function bodyPictures(body: string): Map<string, number> {
  const written = new Map<string, number>();
  for (const [markdown] of body.matchAll(pictureSyntax())) {
    written.set(markdown, (written.get(markdown) ?? 0) + 1);
  }
  return written;
}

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
