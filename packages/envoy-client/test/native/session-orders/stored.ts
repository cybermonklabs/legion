import { envelopeText } from "../envelope-text";
import { SESSION } from "../session-judge/context";
import { SessionService } from "../session-mail/service";
import type { Moment } from "../session-mail/types";
import { observesLists } from "./list-stores";
import { HeldClock, hex } from "./wire";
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

export function stores(world: World, project: string, live: Live, mode?: string): void {
  world.messages += 1;
  const id = hex(world.messages, 64);
  const text = envelopeText(`m${world.messages}`);
  const payload = JSON.stringify({ delivery: { mode } });
  const body = mode === undefined ? text : JSON.stringify({ ...JSON.parse(text), payload });
  const direct = { origin_subject: `notifications.agent.${project}.${SESSION}` };
  const seq = world.service.store(SESSION, {
    id,
    body,
    project,
    ...(mode === undefined ? {} : direct),
  });
  if (seq !== undefined) isStored(world, seq, id, project, mode);
  else if (mode !== undefined) world.heldModes = new Map(world.heldModes).set(id, mode);
  lives(world, live);
}

/** @internal The oldest message at the host is copied once more, or else the last one. A restored log can lack it. */
export function storesAgain(world: World, handled = false): boolean {
  const copies = world.copies.filter(({ store }) => store === world.store);
  let copy =
    copies.find(({ id }) => world.host.open.some(({ name }) => name === id)) ?? copies.at(-1);
  if (handled) {
    copy = undefined;
    for (const candidate of copies) if (world.host.handled.has(candidate.id)) copy = candidate;
  }
  if (copy === undefined || world.lostFromLog.includes(copy.id)) return false;
  const seq = world.service.copyAgain(SESSION, copy.id);
  isStored(world, seq, copy.id, copy.project, copy.mode);
  lives(world, "comes");
  return true;
}

export function storesGap(world: World): void {
  world.service.storeGap(SESSION);
  world.last += 1n;
  lives(world, "comes");
}

function isStored(world: World, seq: bigint, id: string, project: string, mode?: string): void {
  world.last = seq;
  const copy = { store: world.store, seq, id, project, ...(mode === undefined ? {} : { mode }) };
  world.copies = [...world.copies, copy];
}

export function readsFanout(world: World): boolean {
  if (!world.service.settings.isFanoutHeld) return false;
  world.service.holdFanout(false);
  for (const entry of world.own.plain.mailboxes.entries.get(SESSION) ?? []) {
    if (entry.seq <= world.last) continue;
    if (entry.type === "copy") {
      const { id, project } = entry.message;
      isStored(world, entry.seq, id, project, world.heldModes.get(id));
    } else world.last = entry.seq;
  }
  world.heldModes = new Map();
  lives(world, "late");
  return true;
}

export function holdsFanout(world: World): boolean {
  if (world.service.settings.isFanoutHeld) return false;
  world.service.holdFanout(true);
  return true;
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
    const messages = new Set(
      log.entries.flatMap((entry) => (entry.kind === "message" ? [entry.message.id] : []))
    );
    world.lostFromLog = world.copies.map(({ id }) => id).filter((id) => !messages.has(id));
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
      observesLists(world);
      return;
    }
    case "the log":
      service.restore({ log }, { log: "log-2" });
      observesLists(world);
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
  observesLists(world);
  world.judge.restored(world.store, world.service.place(SESSION).seq);
}

/** @internal The mailboxes from before a restore are in force again, whole and under their own id. */
export function standsAgain(world: World, { mailboxes }: Pick<Moment, "mailboxes">): void {
  world.service.restore({ mailboxes }, { mailboxes: mailboxes.id }, mailboxes.last);
  world.store = mailboxes.id;
  world.last = mailboxes.last;
  world.judge.restored(world.store, world.service.place(SESSION).seq);
  observesLists(world);
}

/** @internal The mailboxes go back under their own id, as no restore of a right service leaves them. */
export function goesBack(world: World, { mailboxes }: Pick<Moment, "mailboxes">): void {
  const { own } = world;
  own.becomes({ ...own.plain, mailboxes: structuredClone(mailboxes) });
  world.last = mailboxes.last;
  world.copies = world.copies.filter(
    ({ seq, store }) => store !== mailboxes.id || seq <= mailboxes.last
  );
  world.judge.restored(world.store, world.service.place(SESSION).seq);
}

/** @internal A message can be copied only by the list in fan-out's own row. */
export function hasList({ own }: World): boolean {
  const row = own.plain.fanout.rows.get(SESSION);
  return row !== undefined && !row.ended;
}

/** @internal Both stores come back from before the session's first list, under new ids. */
export function losesLists(world: World): void {
  const { log, records } = new SessionService(new HeldClock(world.now)).moment();
  world.service.restore({ log, records }, { log: "log-lost", records: "records-lost" });
  observesLists(world);
  world.lostFromLog = world.copies.map(({ id }) => id);
  world.moment = world.service.moment();
  world.judge.restored(world.store, world.service.place(SESSION).seq);
}
