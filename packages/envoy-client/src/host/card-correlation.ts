import { createHash, createHmac } from "node:crypto";
import { readInboundCard } from "../inbound-card";
import { type HandledIdentity, identityKeys, type PersonIdentity } from "./identity";

export function mark(identity: HandledIdentity, secret: string): string {
  const keys = identityKeys(identity);
  if (keys.length === 0 || secret.length === 0)
    throw new Error("Card correlation requires a source-bound identity and metadata secret");
  return createHmac("sha256", secret)
    .update(JSON.stringify(["envoy-card-v1", [...keys].sort()]))
    .digest("hex");
}

export function addCardMark(content: string, value: string): string {
  if (readInboundCard(content) === undefined || !/^[0-9a-f]{64}$/.test(value)) {
    throw new Error("Card correlation requires a root Envoy card and a valid mark");
  }
  const [head, ...rest] = withoutCardMark(content).split("\n");
  return [head, `  mark: ${value}`, ...rest].join("\n");
}

/** The card as a person reads it: the mark only tells the host which card this is. */
export function withoutCardMark(content: string): string {
  const lines = content.split("\n");
  if (lines[0] !== "envoy:") return content;
  let end = 1;
  while (lines[end]?.startsWith("  ")) end++;
  return lines.filter((line, index) => index >= end || !/^ {2}mark:/.test(line)).join("\n");
}

export function readCardMark(content: string): string | undefined {
  const lines = content.split("\n");
  if (lines[0] !== "envoy:") return undefined;
  let value: string | undefined;
  for (let i = 1; i < lines.length; i++) {
    const line = lines[i];
    if (line === undefined || !line.startsWith("  ")) break;
    if (!line.startsWith("  mark:")) continue;
    const match = /^ {2}mark: ([0-9a-f]{64})$/.exec(line);
    if (value !== undefined || match === null) return undefined;
    value = match[1];
  }
  return value;
}

export function personInputUuid(
  sessionId: string,
  dispatchId: string,
  attempt: number,
  mode: PersonIdentity["mode"]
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
  const bytes = createHash("sha256")
    .update(JSON.stringify(["envoy-person-input-v1", sessionId, dispatchId, attempt, mode]))
    .digest();
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x80;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = bytes.subarray(0, 16).toString("hex");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
