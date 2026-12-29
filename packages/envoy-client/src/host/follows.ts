import {
  githubNamedOnlyKind,
  legacyAgentSubject,
  perSessionForm,
  topicForms,
  topicNamesGithubKind,
  underPerSessionFormPrefix,
} from "@legion/contracts";
import { interestMatchForms, subjectsOverlap } from "../stream-topics";

export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

export interface FollowSpan {
  readonly since: number;
  readonly until?: number | undefined;
}

export type Follow = readonly [topic: string, span: FollowSpan];

export interface StoredMail {
  readonly subject: string;
  readonly storedAtMs: number;
}

export function isOwnSubject(sessionID: string, subject: string): boolean {
  return (
    topicForms(subject).includes(legacyAgentSubject(sessionID)) ||
    perSessionForm(subject)?.session === sessionID
  );
}

export function isFollowedMail(
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf: (topic: string) => readonly string[] = topicForms
): boolean {
  if (underPerSessionFormPrefix(mail.subject)) return false;
  const forms = interestMatchForms(mail.subject);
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

export function isForMainConversation(
  sessionID: string,
  follows: Iterable<Follow>,
  mail: StoredMail,
  patternsOf?: (topic: string) => readonly string[]
): boolean {
  return isOwnSubject(sessionID, mail.subject) || isFollowedMail(follows, mail, patternsOf);
}
