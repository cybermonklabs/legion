import { canonicalRole, claimProject, roleClaimKey } from "./subject-project";
import { AGENT_TOPIC_PREFIX, ROLE_TOPIC_PREFIX } from "./subject";

export const FORGED_TOPIC_REASON = "forged_topic";

function claim(role: string): string | undefined {
  const parsed = canonicalRole(role);
  const project = claimProject(parsed.name, parsed.legacy ? undefined : parsed.project);
  return project instanceof Error ? undefined : roleClaimKey(project, parsed.name);
}

export function topicRefusal(storedSubject: string, envelopeTopic: string): string {
  if (storedSubject.startsWith(ROLE_TOPIC_PREFIX)) {
    const stored = claim(storedSubject.slice(ROLE_TOPIC_PREFIX.length));
    const topic = envelopeTopic.startsWith(ROLE_TOPIC_PREFIX)
      ? claim(envelopeTopic.slice(ROLE_TOPIC_PREFIX.length))
      : undefined;
    return stored !== undefined && stored === topic ? "" : FORGED_TOPIC_REASON;
  }
  if (storedSubject.startsWith(AGENT_TOPIC_PREFIX)) {
    const rest = storedSubject.slice(AGENT_TOPIC_PREFIX.length);
    const dot = rest.indexOf(".");
    if (dot < 0) return "";
    return envelopeTopic === `${AGENT_TOPIC_PREFIX}${rest.slice(dot + 1)}` || envelopeTopic === storedSubject
      ? ""
      : FORGED_TOPIC_REASON;
  }
  return storedSubject.startsWith("notifications.team.") && storedSubject !== envelopeTopic
    ? FORGED_TOPIC_REASON
    : "";
}
