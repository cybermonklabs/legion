import type { SessionCallRefusal } from "@legion/contracts/envoy-native";
import { DAY_MS } from "../clock";
import type { Call } from "../events";

export const GIVEN_UP_MS = 5_000;
export const LONGER = 1.25;
const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];
const LEAST_WAIT_MS = 1_000;

/** When one kind of call may go again at the earliest, and when it has to at the latest. */
export interface Lane {
  open: Call | undefined;
  step: number;
  /** Tries that went with their connection. A library may count them for its next pause, or not. */
  cut: number;
  least: number;
  most: number;
  namedLeast: number;
  namedMost: number;
  /** A malformed request goes again no sooner than after the next heartbeat. */
  awaitsBeat: boolean;
  isMalformed: boolean;
  /** Until when a second answer would hold it, if it counted. */
  secondUntil: number;
  /** The first try since the last good answer that got none, and when that was sure. */
  trouble: Trouble | undefined;
}

export interface Trouble {
  readonly least: number;
  readonly most: number;
}

export function newLane(): Lane {
  return {
    open: undefined,
    step: 0,
    cut: 0,
    least: 0,
    most: 0,
    namedLeast: 0,
    namedMost: 0,
    awaitsBeat: false,
    isMalformed: false,
    secondUntil: 0,
    trouble: undefined,
  };
}

/** A trouble goes on, or begins. One that a library may pass over has no latest beginning yet. */
export function goesOn(
  before: Trouble | undefined,
  least: number,
  most = Number.POSITIVE_INFINITY
): Trouble {
  const last = before?.most ?? Number.POSITIVE_INFINITY;
  return { least: before?.least ?? least, most: Math.min(last, most) };
}

export function pauseOf(step: number): number {
  return PAUSES_MS[Math.min(step, PAUSES_MS.length - 1)] ?? 0;
}

function pauseFrom(lane: Lane, call: Call, at: number): void {
  lane.trouble ??= { least: call.at, most: at };
  lane.least = at + pauseOf(lane.step - lane.cut);
  lane.most = at + pauseOf(lane.step) * LONGER;
  lane.step += 1;
}

/** A call without an answer is given up after its time, and its pause begins. */
export function tick(lane: Lane, now: number, isCut: boolean): void {
  if (lane.open === undefined || now < lane.open.at + GIVEN_UP_MS) return;
  pauseFrom(lane, lane.open, lane.open.at + GIVEN_UP_MS);
  if (isCut) lane.cut += 1;
  lane.open = undefined;
}

export function leastOf(lane: Lane): number {
  if (lane.awaitsBeat) return Number.POSITIVE_INFINITY;
  return Math.max(lane.least, lane.namedLeast);
}

/** Until when the next call of this kind may wait, if no answer comes to the one that is out. */
export function mostOf(lane: Lane): number {
  if (lane.awaitsBeat) return Number.POSITIVE_INFINITY;
  const named = Math.max(lane.most, lane.namedMost);
  if (lane.open === undefined) return named;
  return Math.max(named, lane.open.at + GIVEN_UP_MS + pauseOf(lane.step) * LONGER);
}

export function connectionStands(lane: Lane): void {
  if (lane.open !== undefined) {
    lane.step += 1;
    lane.cut += 1;
  }
  lane.open = undefined;
  lane.least = 0;
  lane.most = 0;
  lane.awaitsBeat = false;
}

export function answers(lane: Lane, call: Call): void {
  if (lane.open?.id === call.id) lane.open = undefined;
  lane.step = 0;
  lane.cut = 0;
  lane.least = 0;
  lane.most = 0;
  lane.namedLeast = 0;
  lane.namedMost = 0;
  lane.isMalformed = false;
  lane.trouble = undefined;
}

export function answersNothing(lane: Lane, call: Call, now: number): void {
  if (lane.open?.id !== call.id) return;
  lane.open = undefined;
  pauseFrom(lane, call, now);
}

export function namesWait(lane: Lane, ms: number, now: number): void {
  const wait = Math.max(ms, LEAST_WAIT_MS);
  lane.namedLeast = now + Math.min(wait, DAY_MS);
  lane.namedMost = now + Math.min(wait * LONGER, DAY_MS);
}

/** An answer to a try that was given up names a wait. A library may keep it, or go by its own pause. */
export function mayWait(lane: Lane, ms: number, now: number): void {
  const wait = Math.min(Math.max(ms, LEAST_WAIT_MS) * LONGER, DAY_MS);
  lane.namedMost = Math.max(lane.namedMost, now + wait);
}

export function refuses(lane: Lane, call: Call, refusal: SessionCallRefusal, now: number): void {
  const { isMalformed, trouble } = lane;
  answers(lane, call);
  lane.trouble = trouble ?? { least: call.at, most: now };
  if (refusal.code === "unavailable") {
    lane.isMalformed = isMalformed;
    namesWait(lane, refusal.retry_after_ms ?? 0, now);
    return;
  }
  lane.awaitsBeat = true;
  lane.isMalformed = true;
}
