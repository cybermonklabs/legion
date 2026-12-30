import type { Client } from "./state";

/** Another mailbox: its numbers start anew, and what the host has open or has done is known by its id alone. */
export function newMailbox(client: Client, id: string): void {
  const { mail } = client;
  if (mail.mailboxId === id || mail.pastMailboxes.has(id)) return;
  if (mail.mailboxId !== undefined) mail.pastMailboxes.add(mail.mailboxId);
  const isFirst = mail.mailboxId === undefined;
  mail.mailboxId = id;
  if (isFirst) return;
  mail.number = undefined;
  mail.reach = 0;
  mail.reading += 1;
  mail.hasPage = false;
  mail.isReset = false;
  mail.queue = [];
  mail.more = false;
  mail.isCut = false;
  mail.numberMost = 0;
  mail.rows = [];
  mail.throughs = [];
  mail.gapHolds = [];
  mail.answered = undefined;
  mail.sentHighest = 0;
  mail.repairUntil = 0;
  mail.highestGiven = 0;
  if (client.flaw === "forgets the open calls at a new mailbox") mail.open.clear();
  for (const refusal of mail.refusals.values()) refusal.seq = undefined;
}
