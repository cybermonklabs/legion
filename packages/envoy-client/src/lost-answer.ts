import { QUESTION_HEAD, textHead } from "./ask-answer";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  directReplyCommand,
  messageReplyCommand,
} from "./delivery";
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

const STOP_END: LostWords = {
  what: "what a Stop did to this message",
  held: "The text was",
  again: "send it yourself",
};

function lostWords(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown,
  commandStart: RegExp,
  isStopEnd = false
): LostWords | undefined {
  if (result.body === undefined) {
    if (error instanceof DispatchWriteLandedError) return undefined;
    if (isStopEnd) return STOP_END;
    return delivery.mode === "btw" ? NO_ANSWER : undefined;
  }
  if (delivery.mode === "btw") return ANSWER;
  const isOfCommand =
    result.command_outcome !== undefined ||
    result.followUp === true ||
    commandStart.test(delivery.body);
  return isOfCommand ? OUTCOME : undefined;
}

interface PostCommands {
  readonly name: string;
  readonly send: string;
  readonly read: string;
}

function commandsOf(delivery: DispatchDelivery): PostCommands | undefined {
  const { direct, id, issueKey, resource } = delivery;
  if (direct === true) {
    return {
      name: `comment ${id}`,
      send: directReplyCommand(id),
      read: commandLine("dispatch_read", { comment: id }),
    };
  }
  if (resource !== "message" || issueKey !== null) return undefined;
  return {
    name: `message ${id}`,
    send: messageReplyCommand(id, issueKey),
    read: commandLine("dispatch_read", { message: id }),
  };
}

function commandsOfEach(delivery: DispatchDelivery): PostCommands {
  const known = commandsOf(delivery);
  if (known !== undefined) return known;
  const { id, issueKey, resource } = delivery;
  const post = {
    name: `${resource} ${id}`,
    read: commandLine("dispatch_read", { [resource]: id }),
  };
  if (resource === "message") return { ...post, send: messageReplyCommand(id, issueKey) };
  return {
    ...post,
    send:
      issueKey === null
        ? "reply in the thread of that comment"
        : commandLine("dispatch_comment", { issue: issueKey, reply_to: id, body: "..." }),
  };
}

function postNamed({ name }: PostCommands, delivery: DispatchDelivery): string {
  return `(${name}): ${textHead(delivery.body, QUESTION_HEAD)}`;
}

function quotedAnswer(held: string, result: DeliveryReplyArgs): string {
  const quoted = result.body ?? result.error ?? "";
  const fence = fenceFor(quoted);
  return `${held}:\n${fence}\n${quoted}\n${fence}`;
}

function noticeOf(
  commands: PostCommands,
  words: LostWords,
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string {
  const { read, send } = commands;
  const { what, held, again } = words;
  const post = postNamed(commands, delivery);
  const text = quotedAnswer(held, result);
  if (!(error instanceof DispatchWriteLandedError || writeOutcomeUnknown(error))) {
    return `Dispatch did not store ${what} ${post}\n${text}\nTo ${again}: ${send}`;
  }
  return `Dispatch may have stored ${what} ${post}\n${text}\nRead the conversation first: ${read}\nIf it is not there, ${again}: ${send}`;
}

export function lostAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string | undefined {
  const commands = commandsOf(delivery);
  const words = lostWords(delivery, result, error, /^\//);
  if (commands === undefined || words === undefined) return undefined;
  return noticeOf(commands, words, delivery, result, error);
}

export function unstoredAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown,
  isStopEnd = false
): string | undefined {
  const words = lostWords(delivery, result, error, /^[/!]/, isStopEnd);
  if (words === undefined) return undefined;
  return noticeOf(commandsOfEach(delivery), words, delivery, result, error);
}

export type AnswerWaitCause =
  | { readonly kind: "sign-in"; readonly error: string }
  | { readonly kind: "older-build" };

export function waitingAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  cause: AnswerWaitCause,
  isStopEnd = false
): string | undefined {
  const words = lostWords(delivery, result, undefined, /^[/!]/, isStopEnd);
  if (words === undefined) return undefined;
  const post = postNamed(commandsOfEach(delivery), delivery);
  const reason =
    cause.kind === "sign-in"
      ? [
          `The sign-in of this session is not accepted, so Dispatch has not confirmed ${words.what} yet ${post}`,
          `The error is: ${cause.error}`,
        ]
      : [`An older build of Dispatch is running and cannot store ${words.what} yet ${post}`];
  return [
    ...reason,
    quotedAnswer(words.held, result),
    "While this session runs, it sends the same text again until Dispatch stores it. Do not send it yourself.",
  ].join("\n");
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
    const notice = told.has(delivery) ? undefined : lostAnswerNotice(delivery, result, error);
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
