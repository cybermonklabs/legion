import type { Actor, Ask, AskTurn, Comment } from "@legion/contracts";
import { ASK_TURNS } from "@legion/contracts/dispatch-api-constants";

export function askTurn(value: string | undefined): AskTurn | undefined {
  return ASK_TURNS.find((known) => known === value);
}

export function askTurnHolder(
  ask: Pick<Ask, "author" | "state" | "waiting_on">,
  lastReply: Pick<Comment, "author"> | undefined
): "you" | Actor | null {
  if (ask.state !== "open" || ask.waiting_on === undefined) return null;
  if (ask.waiting_on === "human") return "you";
  return lastReply?.author.kind === "session" ? lastReply.author : ask.author;
}
