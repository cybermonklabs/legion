import {
  githubNamedOnlyKind,
  legacyAgentSubject,
  perSessionForm,
  topicForms,
  topicNamesGithubKind,
  underPerSessionFormPrefix,
} from "@legion/contracts";
import { subjectsOverlap } from "../stream-topics";

/** How far apart the clock of a host and the clock that dates stored mail may be. */
export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

/** When a topic was followed and, where that has ended, until when, in Unix milliseconds. */
export interface FollowSpan {
  readonly since: number;
  readonly until?: number | undefined;
}

export type Follow = readonly [topic: string, span: FollowSpan];

export interface StoredMail {
  readonly subject: string;
  readonly storedAtMs: number;
}

/** Whether a subject is an address of the session itself. */
export function isOwnSubject(sessionID: string, subject: string): boolean {
  return (
    topicForms(subject).includes(legacyAgentSubject(sessionID)) ||
    perSessionForm(subject)?.session === sessionID
  );
}

/**
 * Whether one of the follows held for the mail's subject when the mail was stored. `patternsOf`
 * gives the subjects that a topic stands for, where that is more than the topic itself.
 */
export function isFollowedMail(
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf: (topic: string) => readonly string[] = topicForms
): boolean {
  if (underPerSessionFormPrefix(mail.subject)) return false;
  const forms = topicForms(mail.subject);
  const namedOnly = forms.map(githubNamedOnlyKind).find((kind) => kind !== undefined);
  for (const [topic, { since, until }] of follows) {
    if (mail.storedAtMs < since - FOLLOW_CLOCK_ALLOWANCE_MS) continue;
    if (until !== undefined && mail.storedAtMs > until + FOLLOW_CLOCK_ALLOWANCE_MS) continue;
    if (namedOnly !== undefined && !topicNamesGithubKind(topic, namedOnly)) continue;
    const patterns = patternsOf(topic);
    if (forms.some((form) => patterns.some((pattern) => subjectsOverlap(pattern, form)))) {
      return true;
    }
  }
  return false;
}

/**
 * Whether mail is for the main conversation of a session. A topic that the conversation no longer
 * follows still counts for mail that was stored before its end.
 */
export function isForMainConversation(
  sessionID: string,
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf?: (topic: string) => readonly string[]
): boolean {
  return isOwnSubject(sessionID, mail.subject) || isFollowedMail(follows, mail, patternsOf);
}
