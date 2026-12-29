import { inboundTimestamp as at } from "../delivery";
import type { RoleName, RoleNotice } from "../native/host";
import type { LeftOut, ReplacedAnswer } from "./records";
import type {
  SessionGap,
  SessionMailNotice,
  SessionNews,
  SessionWord,
  TopicRefusal,
  UnreadableMessage,
} from "./session-mail-types";

export const RECORD_LOST =
  "This session's record of the messages that it handled was lost. A message can come again, and then says so. Commands from before do not run.";
export const PUT_BACK =
  "Messages that this session has had are missing in this conversation. It was put back, or a copy of it took them. You may have acted on them already.";
export const FOLLOWS_GONE =
  "This session follows no topic any more. Its list was lost. Follow again what you need.";
export const HANDLED_ELSEWHERE =
  "Another session has handled this message already. It is here for you to read.";
export const GIVEN_AGAIN = "An operator gives this message again. You may have handled it before.";
export const COMMAND_NOT_RUN =
  "This command did not run now. It may have run before. Send it again to run it.";

const REFUSED_BECAUSE: Readonly<Record<string, string>> = {
  not_a_topic: "it is not written as a topic",
  private_lane: "it belongs to another session, to a role or to Envoy itself",
  name_of_another_session: "it is the direct name of another session or of its subagent",
  private_project: "it names a private project that this session may not see",
  limited_member: "this session works for a member who sees only the projects that name them",
  raw_ci: "it is the raw lane of the CI",
  ci_not_yet: "Envoy's new path does not bring CI events yet",
  no_right: "this session may not follow it",
  list_full: "this session's list of topics is full",
};

const NOT_BROUGHT: Readonly<Record<string, string>> = {
  private_projects: "messages of private projects that this session may not see",
  github_events: "GitHub's events",
  no_project: "messages of no project (teams, Slack, meetings)",
  ci_events: "the CI events of a repository",
  direct_mail: "messages addressed to one session, to a role or to Envoy itself",
};

const ANOTHER_CONNECTION: Readonly<Record<string, string>> = {
  projects: "another list of projects",
  rights: "other rights in them",
  principal: "another person or service behind it",
};

const LOOK_UP = "Look up in Dispatch what you were waiting for.";

const said = (words: Readonly<Record<string, string>>, word: string): string =>
  (Object.hasOwn(words, word) ? words[word] : undefined) ?? word;

const asItCame = (word: unknown): string =>
  `Envoy says something that this program does not know: ${JSON.stringify(word, (_key, value) =>
    typeof value === "bigint" ? value.toString() : value
  )}`;

export function oldPathWords(session: string): string {
  return `Session ${session}, which this one replaced, is on Envoy's old path. Its unread direct messages stayed with it. Open it within three days to get them.`;
}

const wentTo = (session: string, other: string | undefined): string =>
  `Messages to session ${session}, which this one replaced, go to ${other === undefined ? "another session" : `session ${other}`} now.`;

const inheritedMissing = (session: string, since: number | undefined): string =>
  `Messages to session ${session}, which this one replaced, may be missing${since === undefined ? "" : ` since ${at(since)}`}.`;

export interface GapReader {
  readonly sessionId: string;
  readonly topics: readonly string[];
  readonly replacesOthers: boolean;
}

export function gapWords(gap: SessionGap, reader: GapReader): string {
  const { kind, session, since, to } = gap;
  const isOwn = session === reader.sessionId;
  switch (kind) {
    case "lost":
      if (!isOwn) return inheritedMissing(session, since);
      if (gap.followsSlept === true && reader.topics.length > 0)
        return `Messages of these topics since ${at(since)} may be missing: ${reader.topics.join(", ")}. This session follows them again from now on.${reader.replacesOthers ? " Messages to a session that this one replaced may no longer come here." : ""}`;
      return `Messages to this session since ${at(since)} may be missing. ${LOOK_UP}`;
    case "went_to":
      if (!isOwn) return wentTo(session, to);
      return `${to === undefined ? "Another session" : `Session ${to}`} took the place of this one at ${at(since)}. Direct messages since then went there. Messages of this session's topics from that time were not kept.`;
    case "went_back":
      return oldPathWords(session);
    default:
      return asItCame(gap);
  }
}

export function roleGapWords({ role }: RoleName, since: number): string {
  return `Messages to role ${role} since ${at(since)} may be missing. ${LOOK_UP}`;
}

export function unreadableWords({ messageId, reason }: UnreadableMessage): string {
  if (reason.kind === "unreadable")
    return `This program cannot read message ${messageId}. Its sender was told.`;
  const format = reason.format === undefined ? "" : `: it has format ${reason.format}`;
  return `This program cannot read message ${messageId}${format}. Its sender was told. Update this program.`;
}

export function refusedWords({ topic, reason, instead }: TopicRefusal): string {
  const because = said(REFUSED_BECAUSE, reason);
  return `This session does not follow ${topic}: ${because}.${instead === undefined ? "" : ` Follow ${instead} instead.`}`;
}

export function leavesOutWords({ topic, what }: LeftOut): string {
  return `${topic} is followed. It does not bring ${what.map((word) => said(NOT_BROUGHT, word)).join(", or ")}.`;
}

export function addedWords(topics: readonly string[]): string {
  return `This session follows these topics too, from Envoy's old path: ${topics.join(", ")}.`;
}

export function leftOutWords({ count, since }: NonNullable<SessionNews["leftOut"]>): string {
  return `This session follows on more than 1,000 others. Messages to the oldest ${count} do not come here, since ${at(since)}.`;
}

export function replacedWords(
  { session, answer, by }: ReplacedAnswer,
  missingSince: number | "not-known" | undefined
): string | undefined {
  switch (answer) {
    case "held":
      return wentTo(session, by);
    case "went-back":
      return oldPathWords(session);
    case "unknown":
      if (missingSince === undefined) return undefined;
      return inheritedMissing(session, missingSince === "not-known" ? undefined : missingSince);
    default:
      return undefined;
  }
}

export function sessionWords(word: SessionWord): string {
  switch (word.kind) {
    case "project-lost":
      return `This session can no longer see project ${word.project}. Messages of it that were waiting do not show.`;
    case "project-back":
      return `This session can see project ${word.project} again. Messages of it from ${at(word.since)} to ${at(word.until)} may be missing.`;
    case "mail-may-be-missing":
      return "Messages of the last three days may be missing, if this session could not see a project for a time.";
    default:
      return asItCame(word);
  }
}

export function silentWords(since: number, role?: string): string {
  return role === undefined
    ? `No messages have reached this session since ${at(since)}. It tries again by itself.`
    : `No messages to role ${role} have reached this session since ${at(since)}. It tries again by itself.`;
}

export function movingWords(role?: string): string {
  return role === undefined ? "Messages arrive again." : `Messages to role ${role} arrive again.`;
}

export function changesSilentWords(since: number, topics: readonly string[]): string {
  return `Envoy has not answered this change of topics since ${at(since)}: ${topics.join(", ")}. It is sent again by itself.`;
}

export function changesAnsweredWords(topics: readonly string[]): string {
  return `Envoy has answered the change of topics: ${topics.join(", ")}.`;
}

export function statusWords(
  notice: Exclude<
    SessionMailNotice,
    {
      readonly kind:
        | "last-handled"
        | "project-gone"
        | "presence-silent"
        | "presence-answers"
        | "mail-silent"
        | "mail-answers"
        | "changes-silent"
        | "changes-answered";
    }
  >
): string {
  switch (notice.kind) {
    case "sign-in-refused":
      return `No messages arrive now. Another connection of this session is open, or ended just now, with ${said(ANOTHER_CONNECTION, notice.differs)}. This one tries again by itself. That can take 12 minutes.`;
    case "no-rights":
      return "No messages arrive now: Envoy's sign-in does not say what this session may see. The session asks again by itself.";
    case "presence-refused":
      return `No messages arrive now: Envoy refused this session (${notice.code}). The session asks again by itself.`;
    case "presence-unfit":
    case "call-unfit":
      return `Envoy cannot read what this program sends (${notice.field}). Update this program.`;
    default:
      return asItCame(notice);
  }
}

export function roleWords(
  { role }: RoleName,
  notice: Exclude<RoleNotice, { readonly kind: "silent" | "answers" }>
): string {
  switch (notice.kind) {
    case "held":
      return `This session holds role ${role}.`;
    case "pending":
      return `The claim of role ${role} is pending: Envoy's role service does not answer. The session asks again by itself.`;
    case "lost":
      return `This session no longer holds role ${role}.${notice.holder === undefined ? "" : ` Session ${notice.holder} holds it now.`}`;
    case "not-allowed":
      return `This session may not hold role ${role}.`;
    case "newer":
      return `This program cannot read message ${notice.mail.copy} to role ${role}: it has format ${notice.format}. It waits for a newer program. Update this program.`;
    default:
      return asItCame(notice);
  }
}
