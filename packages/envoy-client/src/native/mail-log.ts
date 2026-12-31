import { natsFailureReason } from "../errors";
import type { NativeMailOptions } from "./mail-options";
import type { SessionAct } from "./session";

const WAITS_FOR: Readonly<Record<string, string>> = {
  "sign-in": "a new token",
  answer: "an answer of the service",
  pause: "the end of a pause that the service named",
  "receipt-answer": "an answer to a receipt or a refusal",
  "receipt-pause": "the end of a pause of its receipts or refusals",
  "handled-before": "what the session before has handled",
  "host-list": "its host, before its list can go",
  unknown: "a heartbeat that knows its mail",
  connection: "a connection",
  host: "its host",
};

export function failureText(error: unknown, say = natsFailureReason): string {
  try {
    return say(error);
  } catch {
    return "a failure that cannot be read";
  }
}

export function logLine(
  log: NativeMailOptions["log"],
  { what, since, moves, messageId }: Extract<SessionAct, { kind: "line" }>
): void {
  const from = new Date(since).toISOString();
  const wait = WAITS_FOR[what] ?? what;
  if (moves === undefined) {
    const of = messageId === undefined ? "" : ` for message ${messageId}`;
    log("warn", `session mail: ${what}${of} at ${from}`);
  } else if (moves) log("info", `session mail moves again. It waited for ${wait} since ${from}`);
  else log("warn", `session mail waits for ${wait} since ${from}`);
}
