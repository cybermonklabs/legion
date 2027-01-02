import { ROLE_TOPIC_PREFIX } from "@legion/contracts";

export interface RefusedTopic {
  readonly topic: string;
  readonly reason: string;
}

export interface SubscribeAnswer {
  readonly added: readonly string[];
  readonly already: readonly string[];
  readonly refused: readonly RefusedTopic[];
  readonly warnings: readonly string[];
  readonly registration_error?: string;
}

export interface UnsubscribeAnswer {
  readonly removed: readonly string[];
  readonly kept: readonly string[];
  readonly warnings?: readonly string[];
  readonly registration_error?: string;
}

export const NO_LONGER_LISTED = "Envoy's list of this session no longer holds it";

export const FOLLOW_NOT_SAVED =
  "Not saved yet: this change counts now, and a restart before the session's records answer can undo it.";

export type FollowTool = "envoy_subscribe" | "envoy_unsubscribe";

const STOPPING: ReadonlyMap<string, string> = new Map<FollowTool, string>([
  ["envoy_subscribe", "this session is stopping, so it subscribes to nothing"],
  ["envoy_unsubscribe", "this session is stopping, so it unsubscribes nothing"],
]);

const TOPICS_UNREAD =
  "Envoy's listener does not answer yet, so this session cannot say what it follows, and nothing changed; try again in a minute";

export function inboundOffText(why: string): string {
  return `inbound messages are off for this session: ${why}`;
}

export function followRefusal(
  tool: string,
  {
    stopping,
    off,
    topicsUnread,
  }: {
    readonly stopping: boolean;
    readonly off?: string | undefined;
    readonly topicsUnread?: boolean;
  }
): string | undefined {
  if (stopping) return STOPPING.get(tool);
  if (topicsUnread && tool === "envoy_unsubscribe") return TOPICS_UNREAD;
  return tool === "envoy_subscribe" && off !== undefined ? inboundOffText(off) : undefined;
}

export class RefusedFollows {
  readonly #waiting = new Set<Map<string, string>>();

  async during<Result>(
    follow: (refused: ReadonlyMap<string, string>) => Promise<Result>
  ): Promise<Result> {
    const refused = new Map<string, string>();
    this.#waiting.add(refused);
    try {
      return await follow(refused);
    } finally {
      this.#waiting.delete(refused);
    }
  }

  refuse(topics: readonly string[], reason: string): void {
    for (const refused of this.#waiting) {
      for (const topic of topics) refused.set(topic, reason);
    }
  }
}

function registrationError(error: string | undefined): { readonly registration_error?: string } {
  return error === undefined ? {} : { registration_error: error };
}

export function subscribeAnswer({
  requested,
  followedBefore,
  refused = new Map(),
  warnings = [],
  error,
}: {
  readonly requested: readonly string[];
  readonly followedBefore: ReadonlySet<string>;
  readonly refused?: ReadonlyMap<string, string>;
  readonly warnings?: readonly string[];
  readonly error?: string | undefined;
}): SubscribeAnswer {
  const followed = requested.filter((topic) => !refused.has(topic));
  return {
    added: followed.filter((topic) => !followedBefore.has(topic)),
    already: followed.filter((topic) => followedBefore.has(topic)),
    refused: requested.flatMap((topic) => {
      const reason = refused.get(topic);
      return reason === undefined ? [] : [{ topic, reason }];
    }),
    warnings,
    ...registrationError(error),
  };
}

export function unsubscribeAnswer({
  named,
  removed,
  inbox,
  role,
  followedForRole = [],
  warnings = [],
  error,
}: {
  readonly named: readonly string[] | undefined;
  readonly removed: readonly string[];
  readonly inbox: string;
  readonly role?: string | undefined;
  readonly followedForRole?: readonly string[];
  readonly warnings?: readonly string[];
  readonly error?: string | undefined;
}): UnsubscribeAnswer {
  const stays = new Set([
    inbox,
    ...(role === undefined ? [] : [`${ROLE_TOPIC_PREFIX}${role}`]),
    ...followedForRole,
  ]);
  const kept = [...stays].filter((topic) => named === undefined || named.includes(topic));
  return {
    removed: removed.filter((topic) => !stays.has(topic)),
    kept,
    ...(warnings.length === 0 ? {} : { warnings }),
    ...registrationError(error),
  };
}
