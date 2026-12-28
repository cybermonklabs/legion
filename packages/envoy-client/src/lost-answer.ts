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
  return result.command_outcome !== undefined || delivery.body.startsWith("/")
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

export function lostAnswerNotice(
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  error: unknown
): string | undefined {
  const commands = commandsOf(delivery);
  const words = lostWords(delivery, result, error);
  if (commands === undefined || words === undefined) return undefined;
  const { name, read, send } = commands;
  const { what, held, again } = words;
  const post = `(${name}): ${textHead(delivery.body, QUESTION_HEAD)}`;
  const quoted = result.body ?? result.error ?? "";
  const fence = fenceFor(quoted);
  const text = `${held}:\n${fence}\n${quoted}\n${fence}`;
  if (!(error instanceof DispatchWriteLandedError || writeOutcomeUnknown(error))) {
    return `Dispatch did not store ${what} ${post}\n${text}\nTo ${again}: ${send}`;
  }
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
