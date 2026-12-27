import { failedSendText } from "@legion/contracts/dispatch-api-constants";

import { api } from "../../api/client";
import type { Message } from "../../api/types";
import { deliveryOutcomeState } from "../conversation/delivery";
import type { Attempt, Writes } from "../writes/write-store";
import { press } from "./offer";

function handoffBody(issue: string, block: string | undefined, words: string): string {
  return `${block === undefined ? issue : `${issue}, ${block}`}: ${words}`;
}

export interface SendToAgentWrite {
  readonly block: string | undefined;
  readonly issue: string;
  readonly session: string;
  readonly words: string;
}

export type SendToAgentOutcome =
  | { readonly kind: "sent" | "queued" }
  | { readonly kind: "pending"; readonly messageId: string }
  | { readonly kind: "refused"; readonly refusal: string };

export type SendToAgent = (writes: Writes, write: SendToAgentWrite) => Promise<SendToAgentOutcome>;

export async function sendToAgent(
  writes: Writes,
  { block, issue, session, words }: SendToAgentWrite
): Promise<SendToAgentOutcome> {
  const write: Attempt<Message> = (bounds) =>
    api.createAgentMessage(
      session,
      { body: handoffBody(issue, block, words), delivery: "aside" },
      bounds
    );
  return sendToAgentOutcome(
    await press(writes, `“${words}” to the agent on ${issue}`, "POST", write)
  );
}

export function sendToAgentOutcome(message: Message | null): SendToAgentOutcome {
  if (message === null) return { kind: "sent" };
  const attempt = message.deliveries?.at(-1);
  if (attempt === undefined) return { kind: "sent" };
  const state = deliveryOutcomeState(attempt.state);
  if (state === "failed") {
    return {
      kind: "refused",
      refusal: failedSendText(attempt.error ?? "Dispatch gave no reason.", attempt),
    };
  }
  if (state === "pending") return { kind: "pending", messageId: message.id };
  return { kind: state };
}
