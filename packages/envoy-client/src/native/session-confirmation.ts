import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import type { Follows } from "./follows";
import { type HeartbeatFence, type Session, type Turn, update } from "./session-state";

type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;

function isConfirmed(follows: Follows, lists: number, mail: KnownMail): boolean {
  return (
    mail.list_read &&
    !mail.gaps &&
    lists === follows.listAnswers &&
    follows.base?.log_id === mail.log_id &&
    follows.base.list_seq === mail.list_seq &&
    !follows.projects.isUnsaved &&
    !follows.news.some(({ news }) => news.list !== undefined || news.projectRecord !== undefined)
  );
}

function hostHasAll({ mailbox, row, name }: Session, mail: KnownMail): boolean {
  return (
    mailbox.store === mail.mailbox_id &&
    mailbox.reading === "stands" &&
    mailbox.rest === "none" &&
    mailbox.number.seq >= (mail.newest.get(name) ?? 0n) &&
    row.entries.every(({ place }) => place.kind === "open")
  );
}

/** Moves the host's two times on to the sending of a heartbeat whose answer shows that nothing is missing. */
export function confirm(turn: Turn, { lists, sentAt }: HeartbeatFence, mail: KnownMail): void {
  const { follows, listConfirmedAt = -Infinity, nothingMissingAt, name } = turn.state;
  if (sentAt === undefined || !isConfirmed(follows, lists, mail)) return;
  const at = Math.max(listConfirmedAt, sentAt);
  const nothingAt = Math.max(nothingMissingAt.get(name) ?? -Infinity, sentAt);
  update(turn, {
    listConfirmedAt: at,
    follows: { ...follows, projects: { ...follows.projects, since: at } },
    ...(hostHasAll(turn.state, mail)
      ? { nothingMissingAt: new Map([...nothingMissingAt, [name, nothingAt]]) }
      : {}),
  });
}
