import { envelopeText } from "../envelope-text";
import { SessionService } from "../session-mail/service";
import { HeldClock, hex, SESSION } from "./wire";
import type { World } from "./world";

export const RESTORES = [
  "the mailboxes",
  "the log",
  "the records",
  "the log and the records",
  "the newest list in both",
] as const;
export type Restore = (typeof RESTORES)[number];

type Live = "comes" | "lost" | "late";

export function stores(world: World, project: string, live: Live): void {
  world.messages += 1;
  const id = hex(world.messages, 64);
  const body = envelopeText(`m${world.messages}`);
  const seq = world.service.store(SESSION, { id, body, project });
  if (seq === undefined) throw new Error("no list to copy by");
  isStored(world, seq, id, project);
  lives(world, live);
}

/** @internal The oldest message at the host is copied once more, or else the last one. A restored log can lack it. */
export function storesAgain(world: World): boolean {
  const copies = world.copies.filter(({ store }) => store === world.store);
  const copy =
    copies.find(({ id }) => world.host.open.some(({ name }) => name === id)) ?? copies.at(-1);
  if (copy === undefined || world.lostFromLog.includes(copy.id)) return false;
  world.service.copyAgain(SESSION, copy.id);
  isStored(world, world.last + 1n, copy.id, copy.project);
  lives(world, "comes");
  return true;
}

export function storesGap(world: World): void {
  world.service.storeGap(SESSION);
  world.last += 1n;
  lives(world, "comes");
}

function isStored(world: World, seq: bigint, id: string, project: string): void {
  world.last = seq;
  world.copies = [...world.copies, { store: world.store, seq, id, project }];
}

function lives(world: World, live: Live): void {
  const first = world.ways.length;
  if (world.own.frames === first) return;
  if (live === "lost") {
    world.own.loses(first);
    return;
  }
  const added = world.own.plain.pending.slice(first);
  for (const item of added) {
    if (item.kind !== "delivery") throw new Error("a request came between");
    const link = [world.link, world.old].find((link) => link?.name === item.frame.connection);
    if (link === undefined) throw new Error("a live copy for a closed connection");
    world.ways = [...world.ways, { kind: "live", link }];
  }
  if (live === "comes") for (const _ of added) world.comes(first);
}

export function restores(world: World, what: Restore): void {
  const { moment, service, store } = world;
  if (moment === undefined) throw new Error("no earlier state to restore");
  const { log, records, mailboxes } = moment;
  const before = service.place(SESSION).seq;
  world.restored = [...world.restored, what];
  if (what !== "the mailboxes" && what !== "the records") {
    world.lostFromLog = world.copies.map(({ id }) => id).filter((id) => !log.messages.has(id));
  }
  switch (what) {
    case "the mailboxes": {
      const { last } = mailboxes;
      world.store = "mailbox-2";
      service.restore({ mailboxes }, { mailboxes: world.store }, last);
      world.last = last;
      const stay = world.copies.filter((copy) => copy.store === store && copy.seq <= last);
      world.copies = [...world.copies, ...stay.map((copy) => ({ ...copy, store: world.store }))];
      world.judge.restored(world.store, before < last ? before : last);
      return;
    }
    case "the log":
      service.restore({ log }, { log: "log-2" });
      return;
    case "the records":
      service.restore({ records }, { records: "records-2" });
      break;
    case "the log and the records":
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      break;
    case "the newest list in both": {
      const { last } = world.own.plain.log;
      world.service.restore({ log, records });
      world.service.growLog(last);
    }
  }
  world.judge.restored(world.store, world.service.place(SESSION).seq);
}

/** @internal Fan-out stores by a list, so nothing comes into the mailbox of the session while both stores have none. */
export function hasList({ own }: World): boolean {
  const { log, records } = own.plain;
  return log.lists.has(SESSION) || records.lists.has(SESSION);
}

/** @internal Both stores come back from before the session's first list, under new ids. */
export function losesLists(world: World): void {
  const { log, records } = new SessionService(new HeldClock(world.now)).moment();
  world.service.restore({ log, records }, { log: "log-lost", records: "records-lost" });
  world.lostFromLog = world.copies.map(({ id }) => id);
  world.moment = world.service.moment();
  world.judge.restored(world.store, world.service.place(SESSION).seq);
}
