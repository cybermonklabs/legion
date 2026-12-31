import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { confirmedAt, type Follows } from "./follows";
import { type HeartbeatFence, type Session, type Turn, update } from "./session-state";

type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;

function isListWaiting({ hostQuestion, projects, news }: Follows): boolean {
  return (
    hostQuestion?.taken !== undefined ||
    projects.isUnsaved ||
    news.some(
      ({ news: { list, projectRecord } }) => list !== undefined || projectRecord !== undefined
    )
  );
}

function isConfirmed(follows: Follows, answeredCall: number, mail: KnownMail): boolean {
  return (
    mail.list_read &&
    !mail.gaps &&
    answeredCall === follows.answeredCall &&
    follows.base?.log_id === mail.log_id &&
    follows.base.list_seq === mail.list_seq &&
    follows.base.write === mail.list_write &&
    !isListWaiting(follows)
  );
}

function hostHasAll({ mailbox, row, name }: Session, mail: KnownMail): boolean {
  return (
    mailbox.store === mail.mailbox_id &&
    mailbox.reading === "stands" &&
    !mailbox.hasMore &&
    !mailbox.dropped.some(({ store }) => store === mailbox.store) &&
    mailbox.number.seq >= (mail.newest.get(name) ?? 0n) &&
    row.entries.every(({ place }) => place.kind === "open")
  );
}

/** Moves the host's two times on to the sending of a heartbeat whose answer shows that nothing is missing. */
export function confirm(turn: Turn, { list, sentAt }: HeartbeatFence, mail: KnownMail): void {
  const { follows, listConfirmedAt = -Infinity, nothingMissingAt, name } = turn.state;
  if (!isConfirmed(follows, list.answeredCall, mail)) return;
  const at = Math.max(listConfirmedAt, sentAt);
  const nothingAt = Math.max(nothingMissingAt.get(name) ?? -Infinity, sentAt);
  update(turn, {
    listConfirmedAt: at,
    follows: confirmedAt(follows, at),
    ...(hostHasAll(turn.state, mail)
      ? { nothingMissingAt: new Map([...nothingMissingAt, [name, nothingAt]]) }
      : {}),
  });
}
