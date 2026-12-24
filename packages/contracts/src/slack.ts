import { sanitizeSubjectSegment } from "./subject";

export const SLACK_POST_TEXT_MAX = 4000;

export const SLACK_CHANNEL_ID_PATTERN = /^[CG][A-Z0-9]+$/;

export const SLACK_DIRECT_MESSAGE_CHANNEL_PATTERN = /^D[A-Z0-9]+$/;

export const SLACK_DIRECT_MESSAGE_CLAIMS_KEPT = 5;

export function slackMentionTopic(channel: string): string {
  return `notifications.slack.*.${channel}.mention`;
}

export function slackDirectMessageClaimTopics(
  channel: string,
  ts: string,
  threadTs?: string
): string[] {
  const post = sanitizeSubjectSegment(ts);
  const thread = threadTs === undefined ? post : sanitizeSubjectSegment(threadTs);
  return [
    `notifications.slack.*.${channel}.message`,
    `notifications.slack.*.${channel}.claim.${thread}.${post}`,
  ];
}

export function slackDirectMessageStaleClaims(
  followed: Iterable<string>,
  channel: string
): string[] {
  const prefix = `notifications.slack.*.${channel}.claim.`;
  const claims: { topic: string; at: readonly [number, number] }[] = [];
  for (const topic of followed) {
    if (!topic.startsWith(prefix)) continue;
    const [thread, post, ...rest] = topic.slice(prefix.length).split(".");
    const at = post === undefined ? undefined : slackTsOrder(post);
    if (thread !== undefined && at !== undefined && rest.length === 0) claims.push({ topic, at });
  }
  claims.sort((a, b) => b.at[0] - a.at[0] || b.at[1] - a.at[1]);
  return claims.slice(SLACK_DIRECT_MESSAGE_CLAIMS_KEPT).map((claim) => claim.topic);
}

function slackTsOrder(ts: string): readonly [number, number] | undefined {
  const match = /^(\d{1,12})(?:_(\d{1,6}))?$/.exec(ts);
  if (match === null) return undefined;
  return [Number(match[1]), Number((match[2] ?? "").padEnd(6, "0"))];
}

export function slackTopicChannel(topic: string): string | undefined {
  const [scope, source, , channel] = topic.split(".");
  return scope === "notifications" && source === "slack" ? (channel ?? "") : undefined;
}
