import { AGENT_TOPIC_PREFIX, canonicalRole, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import type { SessionSendText } from "@legion/contracts/envoy-native";
import { LoggableError, messageFor } from "../errors";
import { taskSubagentOwner } from "../task-subagent-address";
import {
  type MessageMetadataArguments,
  publishConfirmationText,
  sendConfirmationText,
} from "../tool-contract";
import type { EnvoyClient, FoundSession } from "../transport";
import type { GivenUpSend, SendEnd, SendTarget, SessionSends } from "./session-mail";

const RECIPIENT_READ_MS = 2_000;
const TEAM_TOPICS = "notifications.team.";

/** What a session's native path gives its tools to send with. */
export type OwnSends = Pick<SessionSends, "isAllowed" | "send">;

/** Where a session may send by itself. */
export interface OwnSendsAs {
  readonly sends: OwnSends;
  /** The address of the task subagent that speaks. */
  readonly subagent?: string | undefined;
  readonly roles?: readonly string[] | undefined;
}

export interface SentAnswer {
  readonly text: string;
  readonly details: Readonly<Record<string, unknown>>;
}

const REFUSED: Readonly<Record<string, string>> = {
  sender: "Envoy does not take this sender",
  not_allowed: "this session has no right to send there",
  project: "this session has no right to that project",
  target: "no agent, role or team has that address",
  message: "Envoy takes no message of that form",
  too_large: "it is too large",
  outside_grant: "the message servers give this session no right to send there",
  role_service: "the service that delivers to roles refused it",
  full: "too many messages of this session wait for Envoy already",
  closing: "this session is stopping",
};

const WAITS: Readonly<Record<string, string>> = {
  unavailable: "Envoy cannot be reached",
  stream_full: "Envoy has no room for messages",
};

const waitText = (reason: string): string =>
  WAITS[reason] ?? `Envoy did not confirm it (${reason})`;

const refusalText = ({ reason, detail }: { readonly reason: string; readonly detail?: string }) =>
  `${REFUSED[reason] ?? `Envoy refused it (${reason})`}${detail === undefined ? "" : `: ${detail}`}`;

const ASK_FIRST = "Ask the recipient before you send it again.";

const givenUpText = ({ may_be_stored, reason }: GivenUpSend): string =>
  `${may_be_stored === true ? "may or may not have been sent" : "was not sent"}: ${waitText(reason)}`;

export function sendTargetText(to: SendTarget): string {
  switch (to.kind) {
    case "agent":
      return to.session;
    case "team":
      return to.topic;
    case "role":
      return `the role ${to.role}`;
  }
}

/** The line for an agent about a message that it was told its session keeps, or nothing where the message is stored. */
export function lostSendText(
  end: SendEnd,
  to: SendTarget,
  subagent: string | undefined
): string | undefined {
  const whose =
    subagent === undefined ? "Your message" : `The message of your subagent ${subagent}`;
  const message = `${whose} ${end.id} to ${sendTargetText(to)}`;
  switch (end.outcome) {
    case "stored":
      return undefined;
    case "refused":
      return end.may_be_stored === true
        ? `${message} may or may not have been sent: a first try had no answer, and a later one was refused: ${refusalText(end)}. ${ASK_FIRST}`
        : `${message} was not sent: ${refusalText(end)}. Nobody gets it.`;
    case "given-up":
      return `${message} ${givenUpText(end)}, and this session stopped trying. ${end.may_be_stored === true ? ASK_FIRST : "Nobody gets it."}`;
  }
}

interface SendingSession {
  readonly sessionId: string;
  finishSends(withinMs?: number): Promise<readonly GivenUpSend[]>;
}

/** The sessions of one program that can still have messages to store, those that it left included. */
export class SendingSessions {
  readonly #sessions = new Set<SendingSession>();

  add(session: SendingSession): void {
    this.#sessions.add(session);
  }

  left(session: SendingSession): void {
    void session.finishSends().then(() => this.#sessions.delete(session));
  }

  /** One line for the screen and the log about each message that is not stored in that time. */
  async finish(withinMs: number): Promise<readonly string[]> {
    const lines = await Promise.all(
      [...this.#sessions].map(async (session) =>
        (await session.finishSends(withinMs)).map(
          (end) =>
            `the message ${end.id} from session ${session.sessionId} to ${sendTargetText(end.to)} ${givenUpText(end)}, and the session has ended`
        )
      )
    );
    return lines.flat();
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
  { sends, subagent, roles }: OwnSendsAs,
  to: SendTarget,
  said: SessionSendText,
  key: string | undefined,
  stored: (end: Stored) => SentAnswer
): Promise<SentAnswer> {
  const answer = await sends.send({
    to,
    said,
    ...(key === undefined ? {} : { key }),
    ...(subagent === undefined || to.kind !== "agent" ? {} : { subagent }),
    ...(roles === undefined ? {} : { roles }),
  });
  const target = sendTargetText(to);
  switch (answer.outcome) {
    case "stored":
      return stored(answer);
    case "kept":
      return {
        text: `not sent yet: ${waitText(answer.reason)}. This session keeps the message ${answer.id} to ${target} and sends it by itself as soon as it can, so do not send it again. You hear of it only if it cannot be sent.`,
        details: {
          event_id: answer.id,
          stored: false,
          kept_by_session: true,
          reason: answer.reason,
        },
      };
    case "refused":
      throw new LoggableError(
        `not sent to ${target}: ${refusalText(answer)}. Envoy stored nothing from this call.`
      );
    case "given-up":
      throw new LoggableError(
        `the message ${answer.id} to ${target} ${givenUpText(answer)}, and this session stopped trying`
      );
  }
}

/** The answer of `envoy_send`, or nothing where the listener has to take the message on to Legion. */
export async function sendFromSession(
  as: OwnSendsAs,
  client: Pick<EnvoyClient, "findSession">,
  args: {
    readonly session_id: string;
    readonly message: string;
    readonly idempotency_key?: string;
  } & MessageMetadataArguments
): Promise<SentAnswer | undefined> {
  const session = args.session_id.trim();
  let found: FoundSession | undefined;
  let unread: string | undefined;
  try {
    found = await client.findSession(taskSubagentOwner(session) ?? session, {
      timeoutMs: RECIPIENT_READ_MS,
    });
  } catch (error) {
    unread = messageFor(error);
  }
  if (found?.state === "unknown") {
    if (found.isHandedOn) return undefined;
    throw new LoggableError(`not sent: Envoy knows no session ${session}. Envoy stored nothing.`);
  }
  return sendTo(
    as,
    { kind: "agent", session },
    textOf(args.message, args),
    args.idempotency_key,
    ({ id }) => {
      if (found === undefined)
        return {
          text: `sent ${id} to ${session}. Whether that session exists or runs was not read: ${unread}`,
          details: { event_id: id, recipient: session, confirmed: false },
        };
      const { state, lastSeen } = found;
      const seen = lastSeen === undefined ? {} : { lastSeen };
      const result = {
        envelope: { event_id: id },
        recipient: session,
        confirmed: true,
        duplicate: false,
        recipientState: state === "stopped" ? ("gone" as const) : state,
        state: state === "stopped" ? ("stopped" as const) : ("connected" as const),
        ...seen,
      };
      return {
        text: sendConfirmationText(result),
        details: {
          event_id: id,
          recipient: session,
          recipient_state: result.recipientState,
          confirmed: true,
          state: result.state,
          ...(lastSeen === undefined ? {} : { last_seen: lastSeen }),
        },
      };
    }
  );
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

/** The answer of `envoy_publish`. */
export async function publishFromSession(
  as: OwnSendsAs,
  args: { readonly topic: string; readonly message: string } & MessageMetadataArguments
): Promise<SentAnswer> {
  const { topic } = args;
  return sendTo(as, publishTarget(topic), textOf(args.message, args), undefined, (end) => {
    const event_id = end.event_id ?? end.id;
    if (!topic.startsWith(ROLE_TOPIC_PREFIX))
      return {
        text: `published ${event_id} to the sessions that follow ${topic}. Envoy does not say how many there are.`,
        details: { event_id, topic },
      };
    if (end.holder === undefined)
      return {
        text: `published ${event_id}. No live session holds the role now, so Envoy keeps the message, and the next session to hold the role gets it.`,
        details: { event_id, topic, kept: true },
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
