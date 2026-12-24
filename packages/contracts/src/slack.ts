import { slackThreadSubject } from "./subject";

export const SLACK_POST_TEXT_MAX = 4000;

export const SLACK_CHANNEL_ID_PATTERN = /^[CG][A-Z0-9]+$/;

export const SLACK_DIRECT_MESSAGE_CHANNEL_PATTERN = /^D[A-Z0-9]+$/;

export function slackMentionTopic(channel: string): string {
  return `notifications.slack.*.${channel}.mention`;
}

export function slackDirectMessageClaimTopics(
  channel: string,
  ts: string,
  threadTs?: string
): string[] {
  const topics = [
    `notifications.slack.*.${channel}.message`,
    slackThreadSubject("*", channel, ts, "message"),
  ];
  if (threadTs !== undefined && threadTs !== ts) {
    topics.push(slackThreadSubject("*", channel, threadTs, "message"));
  }
  return topics;
}

export function slackTopicChannel(topic: string): string | undefined {
  const [scope, source, , channel] = topic.split(".");
  return scope === "notifications" && source === "slack" ? (channel ?? "") : undefined;
}
