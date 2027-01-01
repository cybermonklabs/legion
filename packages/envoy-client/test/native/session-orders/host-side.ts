import type { HostWord } from "../../../src/native/host";
import type { SessionEvent, SessionItem, SessionMailNotice } from "../../../src/native/session";
import { isUnfit } from "../session-judge/delivery";
import { asks, forgetsList, nameOf, saves, wholeList, withOne } from "../session-judge/host";
import type { SessionNews, TopicChange } from "../session-judge/types";
import type { World } from "./world";

type LateWord = "save" | "whole";

/** @internal What the host has not answered yet of the two calls that it answers at once otherwise. `next` is what it will
 * be late with. */
export interface Late {
  readonly next: ReadonlySet<LateWord>;
  readonly save:
    | {
        readonly id: number;
        readonly news: SessionNews;
        /** @internal What the host had asked for when it got this save. */
        readonly asked: readonly TopicChange[];
      }
    | undefined;
  readonly isAsked: boolean;
  /** @internal The save that failed. The library hands it over once more, and it says what it said at first. */
  readonly failed: Pick<NonNullable<Late["save"]>, "id" | "asked"> | undefined;
  /** @internal When the host is asked again for what it could not do. Until then that is with the host as before. */
  readonly againAt: number | undefined;
}

export const HOST_CALLS = 2;
const HOST_AGAIN_MS = 5_000;

export const NOT_LATE: Late = {
  next: new Set(),
  save: undefined,
  isAsked: false,
  failed: undefined,
  againAt: undefined,
};

const isUnfitNow = ({ copies, host }: World, name: string): boolean =>
  copies.some((copy) => copy.id === name && isUnfit(copy, host));

/** @internal What the library gives the host. Where the host knows the end of it already, or does not take its mode, its word comes
 * at once. */
export function gives(world: World, call: number, item: SessionItem): SessionEvent | undefined {
  const name = nameOf(item);
  world.outward?.push({ gives: name, slept: item.kind === "gap" && item.followsSlept });
  world.judge.given(item, world);
  const isRefused = world.host.refused.has(name);
  if (item.kind !== "gap" && (isRefused || world.host.handled.has(name))) {
    if (!isRefused) world.judge.said(name, "done", false, world.now);
    return { kind: "word", call, word: isRefused ? "never" : "handled-before" };
  }
  if (isUnfitNow(world, name)) {
    world.host = { ...world.host, refused: withOne(world.host.refused, name) };
    return { kind: "word", call, word: "never" };
  }
  world.host = { ...world.host, open: [...world.host.open, { call, name, item }] };
  return undefined;
}

/** @internal `isListInStep` says that the host gets a save or the question for its whole list in the same step. */
export function tells(world: World, notice: SessionMailNotice, isListInStep: boolean): void {
  const { judge, host } = world;
  world.outward?.push(notice);
  if ("since" in notice) judge.standsStill(notice.since, world.now);
  if (notice.kind === "changes-silent")
    judge.waitsFor(notice.topics, host, world.now, world.askedAt);
  if (notice.kind === "mail-silent") {
    const { againAt = world.now, isAsked, save } = world.late;
    const isListWithHost = isListInStep || isAsked || save !== undefined || world.now < againAt;
    judge.silent(true, world, world.link !== undefined, isListWithHost);
  }
  if (notice.kind === "mail-answers") judge.silent(false, world);
  if (notice.kind === "receipts-silent")
    judge.receiptsSilent(true, world, world.link !== undefined);
  if (notice.kind === "receipts-answered") judge.receiptsSilent(false, world);
  if (notice.kind === "call-unfit") {
    if (!judge.isUnfit(notice.call))
      judge.fail(`service: a ${notice.call} is refused as malformed`);
    judge.tellsUnfit(notice.call);
  }
  if (notice.kind === "last-handled" && !host.handled.has(notice.messageId))
    judge.fail("4: the host hears that it handled a copy that it never handled");
}

export function savesNews(
  world: World,
  { id, news, asked }: NonNullable<Late["save"]>
): SessionEvent {
  const before = world.host;
  world.host = saves(before, news, world.judge.addsBack(news));
  world.judge.saved(news, before, world.host, asked);
  return { kind: "saved", id };
}

export function namesList(world: World): SessionEvent {
  const { host, words } = wholeList(world.host);
  world.host = host;
  world.judge.named(host);
  return { kind: "whole", words };
}

function knowsNone(world: World): SessionEvent {
  world.host = forgetsList(world.host);
  world.judge.knowsNone(world.host);
  return { kind: "whole", words: "not-known" };
}

/** @internal The host will be late with its next answer to such a call. */
export function isLateWith(world: World, ...words: readonly LateWord[]): void {
  world.late = { ...world.late, next: new Set([...world.late.next, ...words]) };
}

export function onTimeWith({ late }: World, what: LateWord): Late["next"] {
  return new Set([...late.next].filter((other) => other !== what));
}

export function isInTime(world: World): void {
  world.late = { ...world.late, next: new Set() };
}

/** @internal The host answers what it was late with, or says that it cannot, and is asked again after 5 seconds. */
export function hostAnswers(
  world: World,
  what: LateWord,
  how: "well" | "not-known" | "failed" = "well"
): boolean {
  const { save, isAsked } = world.late;
  if (what === "save" ? save === undefined : !isAsked) return false;
  world.late = {
    ...world.late,
    ...(what === "save" ? { save: undefined } : { isAsked: false }),
    ...(how === "failed" && { againAt: world.now + HOST_AGAIN_MS }),
  };
  if (save !== undefined && what === "save") {
    if (how !== "well") world.late = { ...world.late, failed: { id: save.id, asked: save.asked } };
    world.take(how === "well" ? savesNews(world, save) : { kind: "save-failed", id: save.id });
  } else if (how === "failed") {
    world.judge.cannotName();
    world.take({ kind: "whole-failed" });
  } else world.take(how === "well" ? namesList(world) : knowsNone(world));
  world.settle();
  return true;
}

export function says(
  world: World,
  at: number,
  word: "handled" | "not-now" | "never",
  settles = true
): void {
  const open = world.host.open[at];
  if (open === undefined) throw new Error("no such call is open at the host");
  const { call, name, item } = open;
  const isRefused =
    word === "never" ||
    (word === "not-now" && isUnfitNow(world, name) && world.judge.isOnlyLive(name));
  let { handled, refused, gaps, gapStores } = world.host;
  if (isRefused) refused = withOne(refused, name);
  else if (word === "handled" && item.kind === "gap") {
    gaps = withOne(gaps, name);
    gapStores = withOne(gapStores, item.gap.mailbox_id);
  } else if (word === "handled") {
    handled = withOne(handled, name);
  }
  world.host = {
    ...world.host,
    handled,
    refused,
    gaps,
    gapStores,
    open: world.host.open.filter((other) => other !== open),
  };
  if (!isRefused) {
    world.judge.said(name, word === "handled" ? "done" : "not-now", item.kind === "gap", world.now);
  }
  world.take({ kind: "word", call, word: word as HostWord });
  if (settles) world.settle();
}

/** @internal The library refuses a message by itself. */
export function turnsAway(world: World, id: string): void {
  world.judge.turnsAway(id, world);
  world.host = { ...world.host, refused: withOne(world.host.refused, id) };
}

export function takesModes(world: World, modes: readonly string[]): void {
  world.host = { ...world.host, modes };
  world.take({ kind: "capabilities", capabilities: modes });
  world.settle();
}

export function changes(world: World, topic: string, kind?: TopicChange["kind"]): void {
  const { host, change } = asks(world.host, topic, kind);
  world.host = host;
  world.askedAt = new Map(world.askedAt).set(change.id, world.now);
  world.take({ kind: "changes", changes: [change] });
  world.settle();
}
