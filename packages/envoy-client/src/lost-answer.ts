import { QUESTION_HEAD, textHead } from "./ask-answer";
import { type DeliveryReplyArgs, type DispatchDelivery, directReplyCommand } from "./delivery";
import { commandLine } from "./dispatch-command";
import { DispatchWriteLandedError, writeOutcomeUnknown } from "./dispatch-http";
import { fenceFor } from "./human-edit";

interface LostWords {
  readonly what: string;
  readonly held: string;
  readonly again: string;
}

const ANSWER: LostWords = {
  what: "your answer to this side question",
  held: "Your answer was",
  again: "send it again",
};

const NO_ANSWER: LostWords = {
  what: "why this side question got no answer",
  held: "The reason was",
  again: "answer the question",
};

const OUTCOME: LostWords = {
  what: "the outcome of this command",
  held: "The outcome was",
  again: "send it again",
};

function lostWords(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): LostWords | undefined {
  if (result.body === undefined) {
    return delivery.mode === "btw" && !(error instanceof DispatchWriteLandedError)
      ? NO_ANSWER
      : undefined;
  }
  if (delivery.mode === "btw") return ANSWER;
  return result.command_outcome !== undefined || /^[/!]/.test(delivery.body) ? OUTCOME : undefined;
}

function postOf(delivery: DispatchDelivery): string {
  return `(${delivery.resource} ${delivery.id}): ${textHead(delivery.body, QUESTION_HEAD)}`;
}

function replyCommand(delivery: DispatchDelivery): string | undefined {
  const { direct, resource, id, issueKey } = delivery;
  if (direct === true) return directReplyCommand(id);
  const issue = issueKey === null ? {} : { issue: issueKey };
  if (resource === "message") {
    return commandLine("dispatch_message", { ...issue, in_reply_to: id, body: "..." });
  }
  return issueKey === null
    ? undefined
    : commandLine("dispatch_comment", { ...issue, reply_to: id, body: "..." });
}

function quotedAnswer(held: string, result: DeliveryReplyArgs): string {
  const quoted = result.body ?? result.error ?? "";
  const fence = fenceFor(quoted);
  return `${held}:\n${fence}\n${quoted}\n${fence}`;
}

export function waitingAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  reason: string
): string | undefined {
  const words = lostWords(delivery, result, undefined);
  if (words === undefined) return undefined;
  return [
    `The sign-in of this session is not accepted, so Dispatch did not store ${words.what} yet ${postOf(delivery)}`,
    `The error is: ${reason}`,
    quotedAnswer(words.held, result),
    "This session sends the same text again until Dispatch stores it. Do not send it yourself.",
  ].join("\n");
}

export function lostAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string | undefined {
  const words = lostWords(delivery, result, error);
  if (words === undefined) return undefined;
  const { what, held, again } = words;
  const post = postOf(delivery);
  const text = quotedAnswer(held, result);
  const send = replyCommand(delivery) ?? "reply in the thread of that comment";
  if (!(error instanceof DispatchWriteLandedError || writeOutcomeUnknown(error))) {
    return `Dispatch did not store ${what} ${post}\n${text}\nTo ${again}: ${send}`;
  }
  const read = commandLine("dispatch_read", { [delivery.resource]: delivery.id });
  return `Dispatch may have stored ${what} ${post}\n${text}\nRead the conversation first: ${read}\nIf it is not there, ${again}: ${send}`;
}

export interface LostAnswers {
  tell(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    sessionId: string,
    error: unknown
  ): void;
  watch(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    sessionId: string,
    post: Promise<void>
  ): Promise<void>;
}

export function lostAnswers(show: (notice: string, sessionId: string) => void): LostAnswers {
  const told = new WeakSet<DispatchDelivery>();
  const tell: LostAnswers["tell"] = (delivery, result, sessionId, error) => {
    const notice =
      told.has(delivery) || delivery.direct !== true
        ? undefined
        : lostAnswerNotice(delivery, result, error);
    if (notice === undefined) return;
    told.add(delivery);
    show(notice, sessionId);
  };
  return {
    tell,
    async watch(delivery, result, sessionId, post) {
      try {
        await post;
      } catch (error) {
        tell(delivery, result, sessionId, error);
        throw error;
      }
    },
  };
}
