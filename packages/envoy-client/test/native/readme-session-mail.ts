import {
  openSessionMail,
  type SessionMail,
  type SessionMailOpening,
  type SessionMailOptions,
  type SessionNews,
  type TopicChange,
} from "@legion/envoy-client/session-mail";

/** The host's own record. Each write is on disk once its promise resolves. */
export interface Store {
  start(): SessionMailOptions;
  isHandled(id: string): boolean;
  handled(id: string, listConfirmedAt?: number): Promise<void>;
  save(news: SessionNews): Promise<void>;
  topics(): Promise<readonly TopicChange[]>;
}

export function openMail(
  opening: Omit<SessionMailOpening, "host" | "start">,
  store: Store,
  show: (text: string) => Promise<void>
): SessionMail {
  const mail: SessionMail = openSessionMail({
    ...opening,
    start: store.start(),
    host: {
      give: async (item) => {
        if (item.kind !== "message" && item.kind !== "copy") {
          await show(`mail: ${item.kind}`);
          item.answer("handled");
          return;
        }
        const id = item.kind === "copy" ? item.mail.copy : item.mail.message_id;
        if (store.isHandled(id)) {
          item.answer("handled-before");
          return;
        }
        await show(item.envelope.payload_summary);
        await store.handled(id, mail.status().listConfirmedAt);
        item.answer("handled");
      },
      tell: ({ role }, { kind }) => opening.log("info", `role ${role}: ${kind}`),
      tellSession: ({ kind }) => opening.log("info", `session: ${kind}`),
      save: (news) => store.save(news),
      wholeList: () => store.topics(),
    },
  });
  return mail;
}
