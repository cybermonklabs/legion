import {
  AGENT_TOPIC_PREFIX,
  githubNamedOnlyKind,
  legacyAgentSubject,
  legacyTwin,
  perSessionForm,
  topicForms,
  topicNamesGithubKind,
  underPerSessionFormPrefix,
} from "@legion/contracts";
import { subjectsOverlap } from "../stream-topics";
import { isTaskSubagentAddress } from "../task-subagent-address";

export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

export interface FollowSpan {
  readonly since: number;
  readonly until?: number | undefined;
}

export type Follow = readonly [topic: string, span: FollowSpan];

export interface StoredMail {
  readonly subject: string;
  readonly storedAtMs: number | undefined;
}

export function isOwnSubject(sessionID: string, subject: string): boolean {
  return (
    topicForms(subject).includes(legacyAgentSubject(sessionID)) ||
    perSessionForm(subject)?.session === sessionID
  );
}

export function isOtherSessionsSubject(sessionID: string, subject: string): boolean {
  const topic = legacyTwin(subject) ?? subject;
  return (
    topic.startsWith(AGENT_TOPIC_PREFIX) &&
    !isTaskSubagentAddress(topic.slice(AGENT_TOPIC_PREFIX.length)) &&
    !isOwnSubject(sessionID, subject)
  );
}

export function isFollowedMail(
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf: (topic: string) => readonly string[] = topicForms
): boolean {
  if (underPerSessionFormPrefix(mail.subject)) return false;
  const forms = topicForms(mail.subject);
  const namedOnly = forms.map(githubNamedOnlyKind).find((kind) => kind !== undefined);
  const at = mail.storedAtMs;
  for (const [topic, { since, until = Infinity }] of follows) {
    const isOutside =
      at !== undefined &&
      (at < since - FOLLOW_CLOCK_ALLOWANCE_MS || at > until + FOLLOW_CLOCK_ALLOWANCE_MS);
    if (isOutside) continue;
    if (namedOnly !== undefined && !topicNamesGithubKind(topic, namedOnly)) continue;
    const patterns = patternsOf(topic);
    if (forms.some((form) => patterns.some((pattern) => subjectsOverlap(pattern, form)))) {
      return true;
    }
  }
  return false;
}

export function isForMainConversation(
  sessionID: string,
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf?: (topic: string) => readonly string[]
): boolean {
  return isOwnSubject(sessionID, mail.subject) || isFollowedMail(follows, mail, patternsOf);
}
