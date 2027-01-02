import {
  DISPATCH_ISSUE_TOPIC_PREFIX,
  GITHUB_TOPIC_PREFIX,
  ISSUE_KEY_PATTERN,
} from "@legion/contracts";
import {
  AGENT_INPUT_IN_FAMILY,
  parseAgentInputSubject,
  type SessionMailPageGap,
  type SessionTopicGap,
} from "@legion/contracts/envoy-native";
import { inboundTimestamp as at } from "../delivery";
import type { CiWithoutText, RoleName, RoleNotice } from "../native/host";
import type { SessionMailNotice } from "../native/session-state";
import type { MissingSince, ReplacedAnswer } from "./records-native";
import type { SessionItem, SessionNews, SessionWord } from "./session-mail";

export const RECORD_LOST =
  "This session's record of the messages that it handled was lost. A message can come again, and then says so. Commands from before do not run.";
export const LOST_OR_PUT_BACK =
  "This session's record of the messages that it handled was lost, or this conversation was put back, or a copy of it took messages. Messages that this session has had may be missing here, and you may have acted on them already. A message can come again, and then says so. Commands from before do not run.";
export const PUT_BACK =
  "Messages that this session has had are missing in this conversation. It was put back, or a copy of it took them. You may have acted on them already.";
export const FOLLOWS_GONE =
  "This session follows no topic any more. Its list was lost. Follow again what you need.";
export const HANDLED_ELSEWHERE =
  "Another session has handled this message already. It is here for you to read.";
export const handledElsewhereWords = (id: string, sender: string): string =>
  `Another session has handled message ${id} from ${sender} already. It is here for you to read.`;
export const GIVEN_AGAIN = "An operator gives this message again. You may have handled it before.";
export const COMMAND_NOT_RUN =
  "This command did not run now. It may have run before. Send it again to run it.";

export function daemonLines(verifiedSubject: string): readonly string[] {
  const parsed = parseAgentInputSubject(verifiedSubject);
  return parsed.class === AGENT_INPUT_IN_FAMILY
    ? [`Legion's daemon for ${parsed.input.project} sent this, and Envoy confirms it.`]
    : [];
}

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
  list_too_large: "it does not fit into this session's list of topics",
  not_taken_over:
    "it was followed before, and Envoy did not take it over. Follow it again if you need it",
};

const NOT_BROUGHT: Readonly<Record<string, string>> = {
  private_projects: "messages of private projects that this session may not see",
  github_events: "GitHub's events",
  no_project:
    "messages outside this session's projects (another public project, teams, meetings, a Slack channel)",
  ci_events: "the CI events of a repository",
  direct_mail: "messages addressed to one session, to a role or to Envoy itself",
  not_stored:
    "any message, because Envoy stores none under a name that it matches. Agents publish under notifications.team.<name>, which a session gets only if it works for a full member",
};

type SignInDiffers = NonNullable<
  Extract<SessionMailNotice, { readonly kind: "sign-in-refused" }>["differs"]
>;

const ANOTHER_CONNECTION: Readonly<Record<SignInDiffers, string>> = {
  projects: "another list of projects",
  access: "other rights in them",
  identity: "another person or service behind it",
};

const WITHOUT_TEXT: Readonly<Record<string, string>> = {
  ended: "its text is no longer stored",
  too_large: "its text is too large",
  unavailable: "its text cannot be read now",
};

const LOOK_UP = "Look up in Dispatch what you were waiting for.";

const said = (words: Readonly<Record<string, string>>, word: string): string =>
  (Object.hasOwn(words, word) ? words[word] : undefined) ?? word;

const asItCame = (word: unknown): string =>
  `Envoy says something that this program does not know: ${JSON.stringify(word, (_key, value) =>
    typeof value === "bigint" ? value.toString() : value
  )}`;

function oldPathWords(session: string): string {
  return `Session ${session}, which this one replaced, is on Envoy's old path. Its unread direct messages stayed with it. Open it within three days to get them.`;
}

const wentTo = (session: string, other: string | undefined): string =>
  `Messages to session ${session}, which this one replaced, go to ${other === undefined ? "another session" : `session ${other}`} now.`;

type Start = Extract<MissingSince, { readonly since: number }>;

const sinceWords = ({ since, orEarlier }: Start): string =>
  `since ${at(since)}${orEarlier ? " or earlier" : ""}`;

const lateOnes = ({ orEarlier }: Start, whose: "your" | "its"): string =>
  orEarlier
    ? ""
    : ` Some that reached ${whose} mailbox late can be from up to 72 hours before that.`;

const inheritedMissing = (session: string, start: Start | undefined): string =>
  `Messages to session ${session}, which this one replaced, may be missing${start === undefined ? "." : ` ${sinceWords(start)}.${lateOnes(start, "its")}`}`;

export interface GapReader {
  readonly sessionId: string;
  readonly topics: readonly string[];
  readonly replacesOthers: boolean;
}

export interface Loss {
  readonly start: Start;
  readonly followsSlept: boolean;
}

export function startOf({ since, open_start }: SessionMailPageGap, own: MissingSince): Start {
  if (open_start !== true) return { since, orEarlier: false };
  if (own === undefined || own === "not-known") return { since, orEarlier: true };
  return { since: Math.min(since, own.since), orEarlier: own.orEarlier };
}

type NameOf = (tokens: readonly string[]) => string | undefined;

const issueOf: NameOf = (tokens) =>
  tokens.slice(0, 2).find((token) => ISSUE_KEY_PATTERN.test(token));

const GITHUB_NAME = /^[A-Za-z0-9-]+$/;
const pullRequestOf: NameOf = ([owner = "", repo = "", kind, number = ""]) =>
  kind === "pr" && [owner, repo].every((name) => GITHUB_NAME.test(name)) && /^\d+$/.test(number)
    ? `https://github.com/${owner}/${repo}/pull/${number}`
    : undefined;

const namesIn = (topics: readonly string[], prefix: string, nameOf: NameOf): readonly string[] => [
  ...new Set(
    topics.flatMap((topic) =>
      topic.startsWith(prefix) ? (nameOf(topic.slice(prefix.length).split(".")) ?? []) : []
    )
  ),
];

const NAMED_MAX = 10;
const firstOf = (names: readonly string[], others: string): string => {
  const left = names.length - NAMED_MAX;
  return `${names.slice(0, NAMED_MAX).join(", ")}${left > 0 ? ` and ${left} ${others}` : ""}`;
};

function catchUpWords(topics: readonly string[]): string {
  const issues = namesIn(topics, DISPATCH_ISSUE_TOPIC_PREFIX, issueOf);
  const pullRequests = namesIn(topics, GITHUB_TOPIC_PREFIX, pullRequestOf);
  const ofIssues =
    issues.length === 0
      ? ""
      : ` To see what happened in ${firstOf(issues, "more issues")}, run \`dispatch read --ref dispatch://<KEY>/log --events 50\` for each of them. It prints the newest events, oldest first. If the first one is later than the time above, run it again with a larger number.`;
  const ofPullRequests =
    pullRequests.length === 0
      ? ""
      : ` Look also at these pull requests on GitHub: ${firstOf(pullRequests, "more")}.`;
  return ofIssues + ofPullRequests;
}

export function lossWords(session: string, losses: readonly Loss[], reader: GapReader): string {
  const start: Start = {
    since: Math.min(...losses.map((loss) => loss.start.since)),
    orEarlier: losses.some((loss) => loss.start.orEarlier),
  };
  if (session !== reader.sessionId) return inheritedMissing(session, start);
  const canName = reader.topics.length > 0;
  const words: string[] = [];
  if (canName && losses.some(({ followsSlept }) => followsSlept))
    words.push(
      `Messages of these topics ${sinceWords(start)} may be missing: ${reader.topics.join(", ")}.${lateOnes(start, "your")} This session follows them again from now on.${reader.replacesOthers ? " Messages to a session that this one replaced may no longer come here." : ""}${catchUpWords(reader.topics)}`
    );
  if (!canName || losses.some(({ followsSlept }) => !followsSlept))
    words.push(
      `Messages to this session ${sinceWords(start)} may be missing.${lateOnes(start, "your")} ${LOOK_UP}`
    );
  return words.join(" ");
}

const ONE_LOSS_WITHIN_MS = 60_000;
const LOSS = /^Messages to this session since (\S+)( or earlier)? may be missing\./;

function saidStart(words: string): Start | undefined {
  const [, since, orEarlier] = LOSS.exec(words) ?? [];
  if (since === undefined) return undefined;
  return { since: Date.parse(since), orEarlier: orEarlier !== undefined };
}

/** @internal Whether an agent that reads `told` needs no second line for the loss that `words` tell. */
export function tellsLoss(told: string, words: string): boolean {
  const before = saidStart(told);
  const start = saidStart(words);
  if (before === undefined || start === undefined) return false;
  return before.orEarlier
    ? before.since <= start.since + ONE_LOSS_WITHIN_MS
    : before.since <= start.since && !start.orEarlier;
}

export function gapWords(gap: SessionMailPageGap, sessionId: string): string {
  const { kind, session, since, to } = gap;
  switch (kind) {
    case "went_to":
      if (session !== sessionId) return wentTo(session, to);
      return `${to === undefined ? "Another session" : `Session ${to}`} took the place of this one at ${at(since)}. Direct messages since then went there. Messages of this session's topics from that time were not kept.`;
    case "went_back":
      return oldPathWords(session);
    default:
      return asItCame(gap);
  }
}

export function roleGapWords({ role }: RoleName, before: number): string {
  return `Messages to role ${role} from before ${at(before)} may be missing. ${LOOK_UP}`;
}

export function unreadableRoleWords({ role }: RoleName, copy: string): string {
  return `This program cannot read message ${copy} to role ${role}. Its sender was told.`;
}

export function unreadableWords({
  messageId,
  reason,
}: Extract<SessionItem, { kind: "unreadable" }>): string {
  if (reason.kind === "unreadable")
    return `This program cannot read message ${messageId}. Its sender was told.`;
  const format = reason.format === undefined ? "" : `: it has format ${reason.format}`;
  return `This program cannot read message ${messageId}${format}. Its sender was told. Update this program.`;
}

export function ciEventWords(event: CiWithoutText): string {
  const { kind, action, check, id, attempt, repository, commit, reason } = event;
  const named = check ?? id;
  const which = named === undefined ? `${kind} ${action}` : `${kind} ${action} ${named}`;
  const again = attempt === undefined ? "" : `, attempt ${attempt}`;
  return `CI event ${which}${again} in ${repository} at commit ${commit}: ${said(WITHOUT_TEXT, reason)}. Look it up on GitHub.`;
}

const LIST_CHANGED = "Another program of this session changed its topics, or Envoy lost a change.";

export function refusedWords({ topic, reason, instead }: SessionNews["refused"][number]): string {
  if (reason === "changed_elsewhere")
    return `This session no longer follows ${topic}. ${LIST_CHANGED} Messages of this topic may be missing. Follow it again if you need it.`;
  const because = said(REFUSED_BECAUSE, reason);
  return `This session does not follow ${topic}: ${because}.${instead === undefined ? "" : ` Follow ${instead} instead.`}`;
}

export function keptBackWords(topic: string): string {
  return `This session does not follow ${topic}: Envoy's old path does not bring a topic that reaches messages addressed to another session, to a role or to Envoy itself.`;
}

export function leavesOutWords({ topic, what }: SessionTopicGap): string {
  return `${topic} is followed. It does not bring ${what.map((word) => said(NOT_BROUGHT, word)).join(", or ")}.`;
}

export function movedWords(topics: readonly string[]): string {
  return `This session follows these topics too, from Envoy's old path: ${topics.join(", ")}.`;
}

export function takenOnWords(topic: string): string {
  return `This session follows ${topic}. ${LIST_CHANGED} Unfollow it if you do not need it.`;
}

export function addedBackWords(topic: string): string {
  return `This session follows ${topic} again. ${LIST_CHANGED} Messages of this topic may be missing. Unfollow it if you do not need it.`;
}

export function leftOutWords({ count, since }: NonNullable<SessionNews["leftOut"]>): string {
  return `This session follows on more than 1,000 others. Messages to the oldest ${count} do not come here. The newest of those was replaced at ${at(since)}.`;
}

export function replacedWords(
  { session, answer, by }: ReplacedAnswer,
  missingSince: MissingSince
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

const stretchWords = (start: string, end: string, orEarlier: boolean): string =>
  `from ${start}${orEarlier ? " or earlier" : ""} to ${end}`;

export function sessionWords(word: SessionWord, orEarlier: boolean): string {
  switch (word.kind) {
    case "project-lost":
      return `This session can no longer see project ${word.project}. Messages of it that were waiting do not show.`;
    case "project-back": {
      const { project, since, until } = word;
      const start = at(Math.min(since, until));
      const end = at(Math.max(since, until));
      return `This session can see project ${project} again. Messages of it ${stretchWords(start, end, orEarlier)} may be missing, and any that this session had not read at ${start}.`;
    }
    case "mail-may-be-missing": {
      const { since, until } = word;
      if (since === undefined || until === undefined)
        return "Messages of the last three days may be missing, if this session could not see a project for a time.";
      const start = at(since);
      return `For a time, this session could not see everything that it may see. Messages ${stretchWords(start, at(until), orEarlier)} may be missing, and any that this session had not read at ${start}.`;
    }
    default:
      return asItCame(word);
  }
}

export function silentWords(since: number, role?: string): string {
  return `No messages${role === undefined ? "" : ` to role ${role}`} have reached this session since ${at(since)}. It tries again by itself.`;
}

export function mailSilentWords(since: number): string {
  return `Messages may not have reached this session since ${at(since)}. It tries again by itself.`;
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

const unfitWords = (what: string): string =>
  `Envoy cannot read what this program sends (${what}). Update this program.`;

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
    case "sign-in-refused": {
      const { differs } = notice;
      const how = differs === undefined ? "" : `, with ${ANOTHER_CONNECTION[differs]}`;
      return `No messages arrive now. Another connection of this session is open, or ended just now${how}. This one tries again by itself. That can take 12 minutes.`;
    }
    case "no-rights":
      return "No messages arrive now: Envoy's sign-in does not say what this session may see. The session asks again by itself.";
    case "path-unknown":
      return `No messages arrive now: Envoy's sign-in does not say on which path this session is (${notice.reason}). The session asks again by itself.`;
    case "old-path":
      return "This session is on Envoy's old path now, so no messages arrive on the new one.";
    case "presence-refused":
      return `No messages arrive now: Envoy refused this session (${notice.code}). The session asks again by itself.`;
    case "presence-unfit":
      return unfitWords(notice.field);
    case "call-unfit":
      return unfitWords(notice.call);
    default:
      return asItCame(notice);
  }
}

export function claimedAgainWords({ role }: RoleName): string {
  return `This session lost role ${role} and claims it again. Envoy has not granted the role yet.`;
}

export function roleWords(
  { role }: RoleName,
  notice: Exclude<RoleNotice, { readonly kind: "silent" | "answers" }>
): string {
  switch (notice.kind) {
    case "held":
      return `This session holds role ${role}.`;
    case "pending":
      return `The claim of role ${role} is pending: Envoy does not count the role as free yet. The session asks again by itself.`;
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
