import type { SessionMailHost, TopicChange } from "@legion/envoy-client/session-mail";

export interface OldSide {
  handling(id: string): Promise<void> | undefined;
  start(changes: readonly TopicChange[]): void;
}

export function movingHost(host: SessionMailHost, old: OldSide): SessionMailHost {
  return {
    ...host,
    give: async (item) => {
      const handling = item.kind === "message" ? old.handling(item.mail.message_id) : undefined;
      if (handling === undefined) return host.give(item);
      await handling;
      item.answer("handled-before");
    },
    tellSession: (notice) => {
      host.tellSession(notice);
      if (notice.kind === "old-path") old.start(notice.changes);
    },
  };
}
