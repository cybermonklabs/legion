import type { DispatchEvent } from "../../api/types";
import type { SentencePart } from "../activity/SentenceParts";
import { sessionPart } from "../refs/AgentName";
import {
  DiscardRefusedError,
  EarlierTryKeptError,
  endedWithoutVerdict,
  type RetryWords,
  retryNote,
  SendInterruptedError,
} from "../writes/keyed-write";
import { DEFAULT_MADE, notDiscardedSendNote, notSentSendNote } from "../writes/write-words";

export const UNSUBSCRIBE = "Unsubscribe";

export const UNSUBSCRIBE_SENDING = "Requesting…";

export const UNSUBSCRIBE_REQUESTED = "Unsubscribe requested";

export const UNSUBSCRIBE_REQUESTED_NOTE = `${UNSUBSCRIBE_REQUESTED}. No released agent program can confirm this yet, so it stays here even after the agent has stopped listening. If messages from here still reach the agent, tell it to unsubscribe. If the agent never comes back, you need do nothing.`;

export const UNSUBSCRIBE_NOT_TAKEN = "Could not request the unsubscribe.";

export const UNSUBSCRIBE_RETRY_WORDS: RetryWords = {
  anew: "A Retry makes a new request, which also ends a subscription made since.",
  perhaps: "A Retry can make a new request, which also ends a subscription made since.",
};

export const UNSUBSCRIBE_WIDER =
  "Its subscription covers other issues and documents too, so it cannot be unsubscribed from this one alone.";

export const UNFOLLOW_WHILE_REQUESTED =
  "Its answer and replies can still reach them until the unsubscribe is confirmed.";

export const UNFOLLOW_WIDER =
  "Its answer and replies still reach them through a subscription that also covers other issues and documents.";

export const UNFOLLOW_UNREAD =
  "Its answer and replies may still reach them: this page has not read who is subscribed.";

export function unsubscribeWiderTooltip(via: string | undefined): string {
  return `Subscribed only via ${via}, which also covers other issues and documents — cannot unsubscribe just this one`;
}

export function unsubscribeQuestion(agent: string, from: string, reach?: string): string {
  return [
    `Unsubscribe ${agent} from ${from}?`,
    ...(reach === undefined ? [] : [reach]),
    "The agent's program ends the subscription when it gets your request, and tells the agent.",
    "A request also ends a subscription the agent makes later, however much later.",
    "You cannot take a request back.",
  ].join(" ");
}

export function unsubscribeWriteName(agent: string, from: string): string {
  return `${UNSUBSCRIBE_REQUESTED} for ${agent} from ${from}`;
}

export function unsubscribeNameOfEarlierWrite(name: string): string {
  return name.replace(/^(.*) unsubscribed from (.*)$/su, (_name, agent: string, from: string) =>
    unsubscribeWriteName(agent, from)
  );
}

export function unsubscribeFailure(error: unknown): string {
  if (error instanceof EarlierTryKeptError) return error.message;
  if (error instanceof DiscardRefusedError) {
    return notDiscardedSendNote({ made: DEFAULT_MADE, what: "your unsubscribe request" });
  }
  if (error instanceof SendInterruptedError) {
    return notSentSendNote({ made: DEFAULT_MADE, what: "your unsubscribe request" });
  }
  return error instanceof Error && endedWithoutVerdict(error)
    ? `Your unsubscribe request may have been saved. ${retryNote(true, error, DEFAULT_MADE, UNSUBSCRIBE_RETRY_WORDS)}`
    : UNSUBSCRIBE_NOT_TAKEN;
}

type SubscriptionEvent = Extract<
  DispatchEvent,
  { type: "subscription.remove_requested" | "subscription.removed" }
>;

export function unsubscribeEventLine({ payload, type }: SubscriptionEvent): SentencePart[] {
  const agent = sessionPart(payload.session_id);
  return type === "subscription.removed" && payload.reported === true
    ? ["Unsubscribed ", agent]
    : [`${UNSUBSCRIBE_REQUESTED} for `, agent];
}
