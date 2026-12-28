import { createHash, createHmac } from "node:crypto";
import { readInboundCard } from "../inbound-card";
import {
  type HandledIdentity,
  type Held,
  type Name,
  namesOf,
  type PersonIdentity,
} from "./identity";

const MARKS_LINE = /^ {2}mark: ([0-9a-f]{24}(?: [0-9a-f]{24})*)$/;

function mark({ text, editedAt }: Name, secret: string): string {
  return createHmac("sha256", secret)
    .update(JSON.stringify([text, editedAt]))
    .digest("hex")
    .slice(0, 24);
}

/** One mark for each name of the message, in the order of its names. */
export function marksOf(identity: HandledIdentity, secret: string): readonly string[] {
  return namesOf(identity).map((name) => mark(name, secret));
}

/** Puts the marks of the message on its card, so that the line alone shows a later copy. */
export function addCardMarks(content: string, identity: HandledIdentity, secret: string): string {
  const marks = marksOf(identity, secret);
  if (readInboundCard(content) === undefined || marks.length === 0 || secret === "") {
    throw new Error("Card marks require a root Envoy card, a message with a name and a secret");
  }
  const [head, ...rest] = withoutCardMark(content).split("\n");
  return [head, `  mark: ${marks.join(" ")}`, ...rest].join("\n");
}

export function withoutCardMark(content: string): string {
  const lines = content.split("\n");
  if (lines[0] !== "envoy:") return content;
  let end = 1;
  while (lines[end]?.startsWith("  ")) end++;
  return lines.filter((line, index) => index >= end || !/^ {2}mark:/.test(line)).join("\n");
}

/** The marks of a card, or nothing where it has none, more than one line of them, or a damaged one. */
export function readCardMarks(content: string): readonly string[] | undefined {
  const lines = content.split("\n");
  if (lines[0] !== "envoy:") return undefined;
  let marks: readonly string[] | undefined;
  for (let i = 1; i < lines.length; i++) {
    const line = lines[i];
    if (line === undefined || !line.startsWith("  ")) break;
    if (!line.startsWith("  mark:")) continue;
    const match = MARKS_LINE.exec(line);
    if (marks !== undefined || match?.[1] === undefined) return undefined;
    marks = match[1].split(" ");
  }
  return marks;
}

/** What a line holds of the message on its card, where the record of the message is missing. */
export function heldByMarks(marks: readonly string[], secret: string, seenAt: number): Held {
  return { seenAt, holds: (name) => marks.includes(mark(name, secret)) };
}

/**
 * The UUID of the input that carries one attempt of a person's message, either as the person's own
 * words or as a card. Claude Code skips an input whose UUID it has read before, so the two differ.
 */
export function personInputUuid(
  sessionId: string,
  dispatchId: string,
  attempt: number,
  mode: PersonIdentity["mode"],
  form: "words" | "card" = "words"
): string {
  if (
    sessionId === "" ||
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(dispatchId) ||
    !Number.isSafeInteger(attempt) ||
    attempt < 1 ||
    !["aside", "btw", "steer"].includes(mode)
  ) {
    throw new Error(
      "Person input requires a recipient, validated Dispatch id, positive attempt and delivery mode"
    );
  }
  const name = form === "card" ? "envoy-person-card-v1" : "envoy-person-input-v1";
  const bytes = createHash("sha256")
    .update(JSON.stringify([name, sessionId, dispatchId, attempt, mode]))
    .digest();
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x80;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = bytes.subarray(0, 16).toString("hex");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
