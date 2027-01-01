import {
  DispatchEventSchema,
  legacyTwin,
  SubscriptionRemovedEventPayloadSchema,
  topicForms,
} from "@legion/contracts";
import { commandLine } from "./dispatch-command";
import { documentTopicOf, issueTopic, type OwnerTopic } from "./dispatch-owner";
import { parseFrameJSON } from "./frame-json";
import { rfc3339Millis } from "./rfc3339";

export function followedAsk(
  details: unknown
): { readonly ask: string; readonly owner: OwnerTopic } | null {
  if (typeof details !== "object" || details === null) return null;
  const { follows, issue, document } = details as {
    follows?: unknown;
    issue?: unknown;
    document?: unknown;
  };
  if (typeof follows !== "object" || follows === null) return null;
  const { ask } = follows as { ask?: unknown };
  if (typeof ask !== "string" || ask === "") return null;
  if (typeof issue === "string" && issue !== "") return { ask, owner: issueTopic(issue) };
  if (typeof document !== "string") return null;
  const [project, slug] = document.split("/", 2);
  if (!project || !slug) return null;
  return { ask, owner: { label: document, topic: documentTopicOf(project, slug).topic } };
}

export function followNoticeText(
  { ask, owner }: { readonly ask: string; readonly owner: OwnerTopic },
  topics: readonly string[] | null
): string {
  const subscribe = ownerSubscribeLine(owner, topics);
  return `Following ask ${ask} on ${owner.label}: its answer and replies reach you directly (${commandLine("dispatch_unfollow", { ask })} to stop following it).${subscribe === null ? "" : ` ${subscribe}.`}`;
}

export function ownerSubscribeLine(
  owner: OwnerTopic,
  topics: readonly string[] | null | undefined
): string | null {
  if (topics == null || topics.some((topic) => subscriptionCovers(topic, owner))) return null;
  return `For every event on ${owner.label}: envoy_subscribe ${owner.topic}`;
}

export function subscriptionCovers(topic: string, owner: OwnerTopic): boolean {
  const subject = legacyTwin(owner.topic) ?? owner.topic;
  const base = subject.slice(0, -".>".length).split(".");
  return topicForms(topic).some((filter) => {
    for (const [index, part] of filter.split(".").entries()) {
      if (part === ">") return true;
      if (index >= base.length || (part !== "*" && part !== base[index])) return false;
    }
    return false;
  });
}

export interface SubscriptionRemoval {
  readonly topics: readonly string[];
  readonly askedAt: number | undefined;
}

export function subscriptionRemoval(
  raw: string,
  sessionID: string
): SubscriptionRemoval | undefined {
  let envelope: unknown;
  try {
    envelope = JSON.parse(raw);
  } catch {
    return undefined;
  }
  if (typeof envelope !== "object" || envelope === null) return undefined;
  const { source, payload } = envelope as { source?: unknown; payload?: unknown };
  if (source !== "dispatch" || typeof payload !== "string") return undefined;

  let event: unknown;
  try {
    event = parseFrameJSON(payload);
  } catch {
    return undefined;
  }
  const parsedEvent = DispatchEventSchema.safeParse(event);
  if (!parsedEvent.success || parsedEvent.data.type !== "subscription.removed") return undefined;
  const parsedPayload = SubscriptionRemovedEventPayloadSchema.safeParse(parsedEvent.data.payload);
  if (!parsedPayload.success || parsedPayload.data.session_id !== sessionID) return undefined;
  if (parsedPayload.data.reported === true) return undefined;
  const { created_at: created } = event as { created_at?: unknown };
  const askedAt = typeof created === "string" ? rfc3339Millis(created) : undefined;
  return {
    topics: parsedPayload.data.topics ?? [],
    askedAt: askedAt !== undefined && askedAt > 0 ? askedAt : undefined,
  };
}
