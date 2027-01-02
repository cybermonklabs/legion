import { AGENT_TOPIC_PREFIX, canonicalRole, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import type { SessionSendText } from "@legion/contracts/envoy-native";
import { LoggableError, messageFor } from "../errors";
import { taskSubagentOwner } from "../task-subagent-address";
import {
  type MessageMetadataArguments,
  publishConfirmationText,
  sendConfirmationText,
} from "../tool-contract";
import type { EnvoyClient, MessageRecipient, SendTargetState } from "../transport";
import {
  ASK_FIRST,
  doubtfulRefusalText,
  givenUpText,
  lostSendText,
  refusalText,
  sendTargetText,
  waitText,
} from "./own-send-words";
import type {
  SendAnswer,
  SendEnd,
  SendRequest,
  SendTarget,
  SessionMailOpening,
  SessionSends,
} from "./session-mail";
import type { UnsavedNote } from "./session-mail-host";

const RECIPIENT_READ_MS = 2_000;
const TEAM_TOPICS = "notifications.team.";

export type OwnSends = Pick<SessionSends, "isAllowed" | "send">;

export interface OwnSendsAs {
  readonly sends: OwnSends;
  readonly roles?: readonly string[] | undefined;
}

export interface SentAnswer {
  readonly text: string;
  readonly details: Readonly<Record<string, unknown>>;
}

export interface OpenSends extends OwnSends {
  left(): void;
}

export class SendingSessions {
  readonly #open = new Set<SessionSends>();
  readonly #answers = new Set<Promise<unknown>>();
  readonly #noting = new Set<string>();
  readonly #unread: string[] = [];
  #endsWithinMs: number | undefined;

  constructor(readonly log: SessionMailOpening["log"]) {}

  open(session: string, sends: SessionSends, note: UnsavedNote): OpenSends {
    this.#open.add(sends);
    if (this.#endsWithinMs !== undefined) void sends.close(this.#endsWithinMs);
    const tell = async (end: SendEnd, { to, subagent }: SendRequest): Promise<void> => {
      const text = lostSendText(end, to, subagent);
      if (text === undefined) return;
      const line = `session ${session}: ${text}`;
      if (this.#endsWithinMs === undefined) {
        this.#noting.add(line);
        const isNoted = await note(text, { id: `own-send-${end.id}` }).catch((error: unknown) => {
          this.log("warn", `session ${session}: cannot note a lost send: ${messageFor(error)}`);
          return false;
        });
        if (!this.#noting.delete(line) || isNoted) return;
      }
      this.#keep(line);
    };
    const send = async (request: SendRequest): Promise<SendAnswer> => {
      const answer = await sends.send(request);
      if (answer.outcome === "kept") {
        void answer.later.then((end) => tell(end, request));
        void this.#track(answer.later);
      } else if (this.#endsWithinMs !== undefined) void tell(answer, request);
      return answer;
    };
    return {
      get isAllowed() {
        return sends.isAllowed;
      },
      send: (request) => this.#track(send(request)),
      left: () => void sends.close().then(() => this.#open.delete(sends)),
    };
  }

  async finish(withinMs: number): Promise<readonly string[]> {
    this.#endsWithinMs = withinMs;
    await Promise.all([...this.#open].map((sends) => sends.close(withinMs)));
    await Promise.allSettled([...this.#answers]);
    for (const line of this.#noting) this.#keep(line);
    this.#noting.clear();
    return this.#unread;
  }

  #track<T>(answer: Promise<T>): Promise<T> {
    this.#answers.add(answer);
    const ended = () => this.#answers.delete(answer);
    answer.then(ended, ended);
    return answer;
  }

  #keep(line: string): void {
    this.#unread.push(line);
    this.log("warn", line);
  }
}

function textOf(message: string, metadata: MessageMetadataArguments): SessionSendText {
  const { in_reply_to, supersedes, urgency, expects_reply, expires_at } = metadata;
  return {
    text: message,
    ...(in_reply_to === undefined ? {} : { in_reply_to }),
    ...(supersedes === undefined ? {} : { supersedes }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(expects_reply === undefined ? {} : { expects_reply }),
    ...(expires_at === undefined ? {} : { expires_at }),
  };
}

type Stored = Extract<SendEnd, { readonly outcome: "stored" }>;

async function sendTo(
  { sends, roles }: OwnSendsAs,
  request: Omit<SendRequest, "roles">,
  stored: (end: Stored) => SentAnswer
): Promise<SentAnswer> {
  const answer = await sends.send({ ...request, ...(roles === undefined ? {} : { roles }) });
  const target = sendTargetText(request.to);
  switch (answer.outcome) {
    case "stored":
      return stored(answer);
    case "kept":
      return {
        text: `not confirmed yet: ${waitText(answer.reason)}. This session keeps the message ${answer.id} to ${target} and sends it by itself as soon as it can, so do not send it again. You hear of it only if it cannot be sent.`,
        details: { event_id: answer.id, kept_by_session: true, reason: answer.reason },
      };
    case "refused":
      throw new LoggableError(
        answer.may_be_stored === true
          ? `the message ${answer.id} to ${target} ${doubtfulRefusalText(answer)}`
          : `not sent to ${target}: ${refusalText(answer)}. Envoy stored nothing from this call.`
      );
    case "given-up":
      throw new LoggableError(
        `the message ${answer.id} to ${target} ${givenUpText(answer)}, and this session stopped trying.${answer.may_be_stored === true ? ` ${ASK_FIRST}` : ""}`
      );
  }
}

export async function sendFromSession(
  as: OwnSendsAs & { readonly subagent?: string | undefined },
  client: Pick<EnvoyClient, "findRecipient">,
  args: {
    readonly session_id: string;
    readonly message: string;
    readonly idempotency_key?: string;
  } & MessageMetadataArguments
): Promise<SentAnswer | undefined> {
  if (args.idempotency_key !== undefined) return undefined;
  const session = args.session_id.trim();
  const { subagent } = as;
  let found: MessageRecipient | undefined;
  let unread = "";
  try {
    found = await client.findRecipient(taskSubagentOwner(session) ?? session, {
      timeoutMs: RECIPIENT_READ_MS,
    });
  } catch (error) {
    unread = messageFor(error);
  }
  if (found?.isHandedOn === true) return undefined;
  if (found?.state === "unknown")
    throw new LoggableError(`not sent: Envoy knows no session ${session}. Envoy stored nothing.`);
  const request = {
    to: { kind: "agent", session } as const,
    said: textOf(args.message, args),
    ...(subagent === undefined ? {} : { subagent }),
  };
  return sendTo(as, request, ({ id }) => {
    if (found === undefined || found.state === "unknown")
      return {
        text: `sent ${id} to ${session}. Whether that session exists or runs was not read: ${unread}`,
        details: { event_id: id, recipient: session, confirmed: false },
      };
    const { state, lastSeen } = found;
    const target = targetState(state);
    return {
      text: sendConfirmationText({
        envelope: { event_id: id },
        recipient: session,
        confirmed: true,
        duplicate: false,
        ...target,
        ...(lastSeen === undefined ? {} : { lastSeen }),
      }),
      details: {
        event_id: id,
        recipient: session,
        ...(target.recipientState === undefined ? {} : { recipient_state: target.recipientState }),
        confirmed: true,
        state: target.state,
        ...(lastSeen === undefined ? {} : { last_seen: lastSeen }),
      },
    };
  });
}

function targetState(state: Exclude<MessageRecipient["state"], "unknown">): SendTargetState {
  switch (state) {
    case "no_receiver":
      return { state };
    case "stopped":
      return { recipientState: "gone", state };
    case "live":
    case "unresponsive":
      return { recipientState: state, state: "connected" };
  }
}

function publishTarget(topic: string): SendTarget {
  if (topic.startsWith(ROLE_TOPIC_PREFIX)) {
    const { project, name } = canonicalRole(topic.slice(ROLE_TOPIC_PREFIX.length));
    return { kind: "role", project, role: name };
  }
  if (topic.startsWith(TEAM_TOPICS)) return { kind: "team", topic };
  throw new LoggableError(
    topic.startsWith(AGENT_TOPIC_PREFIX)
      ? `not published: ${topic} is the address of one session. Use envoy_send for it.`
      : `not published: an agent publishes to a role's topic, ${ROLE_TOPIC_PREFIX}<role>, or to a team's topic, ${TEAM_TOPICS}<name>.all, and ${topic} is neither.`
  );
}

export async function publishFromSession(
  as: OwnSendsAs,
  args: { readonly topic: string; readonly message: string } & MessageMetadataArguments
): Promise<SentAnswer> {
  const { topic } = args;
  const request = { to: publishTarget(topic), said: textOf(args.message, args) };
  return sendTo(as, request, (end) => {
    const event_id = end.event_id ?? end.id;
    if (!topic.startsWith(ROLE_TOPIC_PREFIX))
      return {
        text: `published ${event_id} to the sessions that follow ${topic}. Envoy does not say how many there are.`,
        details: { event_id, topic },
      };
    if (end.holder === undefined)
      return {
        text: `published ${event_id}. Envoy stored it for the role and did not say which session holds the role. If none does, the next session to hold it gets the message.`,
        details: { event_id, topic },
      };
    const { session: holder, holder_state: holderState } = end.holder;
    return {
      text: publishConfirmationText(
        {
          envelope: { event_id, topic },
          holder,
          ...(holderState === undefined ? {} : { holderState }),
        },
        { senderNamed: true }
      ),
      details: {
        event_id,
        topic,
        holder,
        ...(holderState === undefined ? {} : { holder_state: holderState }),
      },
    };
  });
}
