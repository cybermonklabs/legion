import type { HostWord } from "../../../src/native/host";
import type { SessionEvent, SessionItem, SessionMailNotice } from "../../../src/native/session";
import type { SessionNews } from "../session-judge/types";
import { asks, nameOf, saves, wholeList, withOne } from "../session-judge/host";
import { SESSION } from "../session-judge/context";
import type { World } from "./world";

type LateWord = "save" | "whole";

/** @internal What the host has not answered yet of the two calls that it answers at once otherwise. `next` is what it will
 * be late with. */
export interface Late {
  readonly next: ReadonlySet<LateWord>;
  readonly save: { readonly id: number; readonly news: SessionNews } | undefined;
  readonly isAsked: boolean;
}

export const NOT_LATE: Late = { next: new Set(), save: undefined, isAsked: false };

/** @internal What the library gives the host. Where the host knows the end of it already, its word comes at once. */
export function gives(world: World, call: number, item: SessionItem): SessionEvent | undefined {
  const name = nameOf(item);
  world.outward?.push({ gives: name, slept: item.kind === "gap" && item.followsSlept });
  world.judge.given(item, world);
  const isRefused = world.host.refused.has(name);
  if (item.kind !== "gap" && (isRefused || world.host.handled.has(name))) {
    if (!isRefused) world.judge.said(name, "done", false, world.now);
    return { kind: "word", call, word: isRefused ? "never" : "handled-before" };
  }
  world.host = { ...world.host, open: [...world.host.open, { call, name, item }] };
  return undefined;
}

export function tells(world: World, notice: SessionMailNotice): void {
  const { judge, host } = world;
  world.outward?.push(notice);
  if ("since" in notice) judge.standsStill(notice.since, world.now);
  if (notice.kind === "changes-silent") judge.waitsFor(notice.topics, host);
  if (notice.kind === "mail-silent") judge.silent(true);
  if (notice.kind === "mail-answers") judge.silent(false);
  if (notice.kind === "call-unfit" && !world.isRefusedByPlan)
    judge.fail(`service: a ${notice.call} is refused as malformed`);
  if (notice.kind === "last-handled" && !host.handled.has(notice.messageId))
    judge.fail("4: the host hears that it handled a copy that it never handled");
}

export function savesNews(world: World, { id, news }: NonNullable<Late["save"]>): SessionEvent {
  const before = world.host;
  world.host = saves(before, news);
  world.judge.saved(news, before, world.host);
  return { kind: "saved", id };
}

export function namesList(world: World): SessionEvent {
  const { host, words } = wholeList(world.host);
  world.host = host;
  world.judge.named();
  return { kind: "whole", words };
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
export function hostAnswers(world: World, what: LateWord, isAble = true): boolean {
  const { save, isAsked } = world.late;
  if (what === "save" ? save === undefined : !isAsked) return false;
  world.late = { ...world.late, ...(what === "save" ? { save: undefined } : { isAsked: false }) };
  if (save !== undefined && what === "save")
    world.take(isAble ? savesNews(world, save) : { kind: "save-failed", id: save.id });
  else {
    if (!isAble) world.judge.cannotName();
    world.take(isAble ? namesList(world) : { kind: "whole-failed" });
  }
  world.settle();
  return true;
}

export function says(world: World, at: number, word: "handled" | "not-now" | "never"): void {
  const open = world.host.open[at];
  if (open === undefined) throw new Error("no such call is open at the host");
  const { call, name, item } = open;
  let { handled, refused, gaps } = world.host;
  if (word === "never") refused = withOne(refused, name);
  else if (word === "handled" && item.kind === "gap") {
    gaps = withOne(gaps, name);
  } else if (word === "handled") {
    handled = withOne(handled, name);
  }
  world.host = {
    ...world.host,
    isAsked:
      world.host.isAsked && !(word === "handled" && item.kind === "gap" && item.followsSlept),
    handled,
    refused,
    gaps,
    open: world.host.open.filter((other) => other !== open),
  };
  if (word !== "never") {
    world.judge.said(name, word === "handled" ? "done" : "not-now", item.kind === "gap", world.now);
  }
  world.take({ kind: "word", call, word: word as HostWord });
  world.settle();
}

export function changes(world: World, topic: string): void {
  const { host, change } = asks(world.host, topic);
  world.host = host;
  world.take({ kind: "changes", changes: [change] });
  world.settle();
}
