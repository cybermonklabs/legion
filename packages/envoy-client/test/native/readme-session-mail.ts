import {
  openSessionMail,
  type RoleGiven,
  type SessionGiven,
  type SessionMail,
  type SessionMailOpening,
  type SessionMailOptions,
  type SessionNews,
  type TopicChange,
} from "@legion/envoy-client/session-mail";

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
  show: (text: string) => Promise<void>,
  handledBefore: readonly string[] | Promise<readonly string[]> = []
): SessionMail {
  const mail: SessionMail = openSessionMail({
    ...opening,
    start: { ...store.start(), handledBefore },
    host: {
      give: async (item) => {
        const { id, text } = read(item);
        if (store.isHandled(id)) {
          item.answer("handled-before");
          return;
        }
        await show(text);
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

function read(item: RoleGiven | SessionGiven): { readonly id: string; readonly text: string } {
  switch (item.kind) {
    case "message": {
      const { ciWithoutText: ci, envelope, givenAgain, givenAt, mail } = item;
      const text =
        ci === undefined
          ? envelope.payload_summary
          : `CI event ${ci.kind} ${ci.action} in ${ci.repository} at ${ci.commit}, without its text: ${ci.reason}`;
      return { id: givenAgain ? `${mail.message_id} ${givenAt}` : mail.message_id, text };
    }
    case "copy":
      return { id: item.mail.copy, text: item.envelope.payload_summary };
    case "gap": {
      const [id, since] =
        "gap" in item
          ? [item.gap.gap_id, item.gap.since]
          : [`gap ${item.role.role} ${item.at}`, item.at];
      return { id, text: `mail since ${new Date(since).toISOString()} can be missing` };
    }
    case "unreadable":
      return {
        id: "messageId" in item ? item.messageId : item.copy,
        text: "a message cannot be read",
      };
  }
}
