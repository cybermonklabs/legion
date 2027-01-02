import type { Result } from "../../../web/src/api/paths";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
import {
  type Ask,
  answers,
  type Endpoint,
  isJsonObject,
  jsonBody,
  named,
  UnmodelledRequest,
} from "../endpoint";
import type { AgentConversation, World } from "../world";

export interface ConversationMark {
  readonly dismissedAt: string | null;
  readonly muted: boolean;
  readonly readThrough: string | null;
}

const heldMarks = new WeakMap<World, Map<string, ConversationMark>>();

let lastEvent = 0;

export function conversationMark(world: World, conversation: AgentConversation): ConversationMark {
  const held = heldMarks.get(world)?.get(conversation.message.id);
  const marked = held?.readThrough ?? null;
  const given = conversation.readThrough;
  const later =
    given === null || (marked !== null && compareTimestamps(marked, given) > 0) ? marked : given;
  return {
    dismissedAt: held?.dismissedAt ?? null,
    muted: held?.muted ?? false,
    readThrough: later,
  };
}

function keep(world: World, conversation: AgentConversation, mark: ConversationMark): void {
  const held = heldMarks.get(world) ?? new Map<string, ConversationMark>();
  heldMarks.set(world, held);
  held.set(conversation.message.id, mark);
}

function writeRecipients(changed: boolean) {
  if (changed) lastEvent += 1;
  return { event_ids: changed ? [lastEvent] : [], items: [], known: true };
}

function conversationOf(world: World, root: string): AgentConversation {
  const found = world.conversations.find((conversation) => conversation.message.id === root);
  if (found === undefined) {
    throw new UnmodelledRequest(`no conversation with an agent has the root ${root} in this world`);
  }
  return found;
}

interface Seen {
  readonly newest: string;
}

function seenOf(value: unknown, what: string): Seen {
  if (isJsonObject(value)) {
    const { newest_reply: newest, unread_replies: unread, ...rest } = value;
    if (
      Object.keys(rest).length === 0 &&
      typeof newest === "string" &&
      Array.isArray(unread) &&
      unread.every((id) => typeof id === "string")
    ) {
      return { newest };
    }
  }
  throw new UnmodelledRequest(`${what} takes newest_reply and unread_replies, each a message id`);
}

function settle(world: World, conversation: AgentConversation, seen: Seen, mute: boolean): boolean {
  const newest = conversation.replies.at(-1);
  if (newest === undefined || newest.id !== seen.newest) return false;
  const mark = conversationMark(world, conversation);
  const dismissedAt = mark.dismissedAt ?? new Date().toISOString();
  const muted = mark.muted || mute;
  keep(world, conversation, { dismissedAt, muted, readThrough: newest.created_at });
  return dismissedAt !== mark.dismissedAt || muted !== mark.muted;
}

type MarkV2 = Result<"/api/v2/me/marks/{kind}/{id}", "get">;

function markOf(root: string, mark: ConversationMark) {
  return {
    dismissed: mark.dismissedAt !== null,
    ...(mark.dismissedAt === null ? {} : { dismissed_at: mark.dismissedAt }),
    id: root,
    kind: "message",
    muted: mark.muted,
  } satisfies MarkV2;
}

function messageRoot(endpoint: Endpoint, ask: Ask): string {
  const { id, kind } = named(endpoint, ask);
  if (kind !== "message") {
    throw new UnmodelledRequest(
      `the fake keeps the marks of conversations with agents, not ${kind}`
    );
  }
  return id ?? "";
}

const MARK = "/api/v2/me/marks/{kind}/{id}";

export const conversationMarkRead: Endpoint = {
  answer: (world, ask) => {
    const root = messageRoot(conversationMarkRead, ask);
    return answers(markOf(root, conversationMark(world, conversationOf(world, root))));
  },
  method: "GET",
  path: MARK,
};

export const conversationMute: Endpoint = {
  answer: (world, ask) => {
    const root = messageRoot(conversationMute, ask);
    const conversation = conversationOf(world, root);
    const { muted, ...seen } = jsonBody(ask);
    if (muted !== true) {
      throw new UnmodelledRequest("the fake writes a message mark only to mute: muted true");
    }
    const changed = settle(world, conversation, seenOf(seen, "muted true"), true);
    return answers({
      ...markOf(root, conversationMark(world, conversation)),
      write_recipients: writeRecipients(changed),
    } satisfies Result<typeof MARK, "patch">);
  },
  method: "PATCH",
  path: MARK,
};

const AGENT_ROW = "agent:";

function namedConversations(world: World, threads: unknown): [string, AgentConversation][] {
  if (!Array.isArray(threads) || threads.length === 0) {
    throw new UnmodelledRequest("expected threads as a nonempty list of row ids");
  }
  return threads.map((id): [string, AgentConversation] => {
    if (typeof id !== "string" || !id.startsWith(AGENT_ROW)) {
      throw new UnmodelledRequest(`the fake dismisses conversations with agents alone, not ${id}`);
    }
    return [id, conversationOf(world, id.slice(AGENT_ROW.length))];
  });
}

function restored(world: World, conversation: AgentConversation): boolean {
  const mark = conversationMark(world, conversation);
  if (mark.dismissedAt === null) return false;
  keep(world, conversation, { ...mark, dismissedAt: null, muted: false });
  return true;
}

export const conversationDismiss: Endpoint = {
  answer: (world, ask) => {
    const { restore, seen_replies: seenReplies, threads, ...rest } = jsonBody(ask);
    const extra = Object.keys(rest).sort();
    if (extra.length > 0) {
      throw new UnmodelledRequest(`unmodelled dismiss field: ${extra.join(", ")}`);
    }
    const rows = namedConversations(world, threads);
    let moved: boolean[];
    if (restore === true && seenReplies === undefined) {
      moved = rows.map(([, conversation]) => restored(world, conversation));
    } else if (restore === undefined && isJsonObject(seenReplies)) {
      moved = rows.map(([id, conversation]) =>
        settle(world, conversation, seenOf(seenReplies[id], `seen_replies[${id}]`), false)
      );
    } else {
      throw new UnmodelledRequest(
        "expected threads with seen_replies, or threads with restore true"
      );
    }
    const dismissed = moved.filter(Boolean).length;
    return answers({
      dismissed,
      write_recipients: writeRecipients(dismissed > 0),
    } satisfies Result<"/api/v1/me/inbox/dismiss", "post">);
  },
  method: "POST",
  path: "/api/v1/me/inbox/dismiss",
};

export const conversationMarkEndpoints: readonly Endpoint[] = [
  conversationMarkRead,
  conversationMute,
  conversationDismiss,
];
