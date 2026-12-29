import { QUESTION_HEAD, textHead } from "./ask-answer";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  directReplyCommand,
  messageReplyCommand,
} from "./delivery";
import { commandLine } from "./dispatch-command";
import {
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "./dispatch-http";
import { dispatchReadBack } from "./dispatch-read-back";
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

const REPLY: LostWords = { what: "the reply", held: "The reply was", again: "send it again" };

function lostWords(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown,
  commandStart: RegExp
): LostWords | undefined {
  if (result.body === undefined) {
    return delivery.mode === "btw" && !(error instanceof DispatchWriteLandedError)
      ? NO_ANSWER
      : undefined;
  }
  if (delivery.mode === "btw") return ANSWER;
  return result.command_outcome !== undefined || commandStart.test(delivery.body)
    ? OUTCOME
    : undefined;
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
  if (quoted === "") return "";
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

export function deliveryReplyReadBack({ id, resource, issueKey }: DispatchDelivery): string {
  const base =
    resource === "message" && issueKey !== null
      ? `/api/v1/issues/${encodeURIComponent(issueKey)}/messages`
      : `/api/v1/${resource === "message" ? "messages" : "comments"}`;
  return dispatchReadBack(`${base}/${encodeURIComponent(id)}`);
}

export function lostAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string | undefined {
  if (error instanceof DispatchWriteUnsettledError && error.terminalReply) {
    const commands = commandsOfEach(delivery);
    const words = lostWords(delivery, result, error, /^[/!]/) ?? REPLY;
    const detail = error.status === undefined ? error.code : `${error.status} ${error.code}`;
    return [
      `Dispatch may have stored ${words.what} ${postNamed(commands, delivery)} (${detail}).`,
      quotedAnswer(words.held, result),
      `Read the conversation before sending another reply with ${deliveryReplyReadBack(delivery)}`,
    ]
      .filter(Boolean)
      .join("\n");
  }
  const commands = commandsOf(delivery);
  const words = lostWords(delivery, result, error, /^\//);
  if (commands === undefined || words === undefined) return undefined;
  return noticeOf(commands, words, delivery, result, error);
}

export function unstoredAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string | undefined {
  if (error instanceof DispatchWriteUnsettledError && error.terminalReply) {
    return lostAnswerNotice(delivery, result, error);
  }
  const words = lostWords(delivery, result, error, /^[/!]/);
  if (words === undefined) return undefined;
  return noticeOf(commandsOfEach(delivery), words, delivery, result, error);
}

export function waitingAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  reason: string
): string | undefined {
  const words = lostWords(delivery, result, undefined, /^[/!]/);
  if (words === undefined) return undefined;
  return [
    `The sign-in of this session is not accepted. This session is waiting for confirmation of ${words.what} ${postNamed(commandsOfEach(delivery), delivery)}`,
    `The error is: ${reason}`,
    quotedAnswer(words.held, result),
    "This session retries under the same key. Read the conversation before trying to send it yourself.",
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
