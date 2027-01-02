import type { Message } from "@legion/contracts";
import { api, isBuildRetired } from "../../api/client";
import { newSendKey } from "../../lib/send-key";
import { deliveryOutcomeState, failedSendWords } from "../conversation/delivery";
import { type Attempt, plainWrite, type Writes } from "../writes/write-store";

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
  | { readonly kind: "reload-to-check" }
  | { readonly kind: "copy-before-reload" }
  | { readonly kind: "refused"; readonly refusal: string };

export type SendToAgent = (writes: Writes, write: SendToAgentWrite) => Promise<SendToAgentOutcome>;

interface SearchSendRecovery {
  readonly text?: string;
  readonly onDraftReplaced?: () => void;
  readonly keepDraft?: (key: string, draftPressedAt: number) => boolean;
}

export async function sendToAgent(
  writes: Writes,
  { block, issue, session, words }: SendToAgentWrite,
  recovery?: SearchSendRecovery
): Promise<SendToAgentOutcome> {
  const key = newSendKey();
  const draftPressedAt = performance.timeOrigin + performance.now();
  const write: Attempt<Message> = (bounds) =>
    api.createAgentMessage(
      session,
      { body: handoffBody(issue, block, words), delivery: "aside" },
      bounds
    );
  let requestKept = false;
  let draftKept = false;
  const message = await writes
    .run({
      detail: null,
      inline: (refusal) => {
        if (!isBuildRetired(refusal)) return true;
        return requestKept ? "claim" : false;
      },
      issue,
      key,
      kind: plainWrite,
      label: `“${recovery?.text ?? words}” to the agent on ${issue}`,
      method: "POST",
      recovery: {
        draftPressedAt,
        keepRefusedDraft: () => {
          draftKept = recovery?.keepDraft?.(key, draftPressedAt) === true;
          if (draftKept) recovery?.onDraftReplaced?.();
          return draftKept;
        },
        onRefusedLabelKept: recovery?.onDraftReplaced,
        onRequestKept: () => {
          requestKept = true;
          recovery?.onDraftReplaced?.();
        },
      },
      presentation: "indicator",
      write,
    })
    .catch((error: unknown) => {
      if (isBuildRetired(error) && !draftKept) return undefined;
      throw error;
    });
  if (message === undefined) {
    return { kind: requestKept ? "reload-to-check" : "copy-before-reload" };
  }
  recovery?.onDraftReplaced?.();
  return sendToAgentOutcome(message);
}

export function sendToAgentOutcome(message: Message | null): SendToAgentOutcome {
  if (message === null) return { kind: "sent" };
  const attempt = message.deliveries?.at(-1);
  if (attempt === undefined) return { kind: "sent" };
  const state = deliveryOutcomeState(attempt.state);
  if (state === "failed") {
    return {
      kind: "refused",
      refusal: failedSendWords(attempt.error ?? "Dispatch gave no reason.", attempt),
    };
  }
  if (state === "pending") return { kind: "pending", messageId: message.id };
  return { kind: state };
}
