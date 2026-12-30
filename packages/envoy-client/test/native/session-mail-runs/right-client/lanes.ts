import type { SessionCallRefusal } from "@legion/contracts/envoy-native";
import { DAY_MS } from "../clock";
import type { Client, Lane, Try } from "./state";

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];
export const NO_ANSWER_MS = 5_000;
const LEAST_MS = 1_000;
const FIVE_MINUTES_MS = 300_000;

export function nowOf({ outside }: Client): number {
  return outside.clock.now();
}

/** A pause that is up to a quarter longer than `ms`. */
export function drawn({ outside }: Client, ms: number): number {
  return ms * (1 + outside.random() / 4);
}

/** Looks again at `at`, if nothing happens before. */
export function wake(client: Client, at: number): void {
  client.wakeAt = Math.min(client.wakeAt, at);
}

/** Whether `at` has come. If not, the client looks again then. */
export function hasCome(client: Client, at: number): boolean {
  if (nowOf(client) >= at) return true;
  wake(client, at);
  return false;
}

export function isFree(client: Client, lane: Lane): boolean {
  if (lane.open !== undefined || lane.waitsForBeat) return false;
  return hasCome(client, Math.max(lane.namedUntil, lane.pausedUntil));
}

export function pause(client: Client, lane: Lane): void {
  const wait = PAUSES_MS[Math.min(lane.step, PAUSES_MS.length - 1)] ?? 0;
  const ms = client.flaw === "waits five minutes" ? FIVE_MINUTES_MS : wait;
  lane.step += 1;
  lane.pausedUntil = client.flaw === "repeats at once" ? 0 : nowOf(client) + drawn(client, ms);
}

export function settle(lane: Lane): void {
  lane.step = 0;
  lane.pausedUntil = 0;
}

export function nameWait(client: Client, lane: Lane, ms: number): void {
  settle(lane);
  const most = client.flaw === "waits thirty days" ? Number.POSITIVE_INFINITY : DAY_MS;
  lane.namedUntil = nowOf(client) + Math.min(drawn(client, Math.max(ms, LEAST_MS)), most);
}

export function requestId(client: Client): string {
  client.requests += 1;
  const program = client.start.presence.client_instance_id.slice("program-".length);
  return `${program.padStart(8, "0")}${String(client.requests).padStart(24, "0")}`;
}

export function trouble(client: Client, what: string): void {
  if (!client.troubles.has(what)) client.troubles.set(what, nowOf(client));
}

/** Mail moves again once nothing of it is in trouble any more. */
export function noTrouble(client: Client, what: string): void {
  client.troubles.delete(what);
  if (client.troubles.size > 0 || !client.hasToldSilence) return;
  client.hasToldSilence = false;
  client.outside.tell({ kind: "mail-answers" });
}

/**
 * Sends one request. `hear` gets each first answer on the connection on which it went out, and says whether it could be
 * used. An answer that comes after the call was given up counts only where `takesLate` is set.
 */
export function send(
  client: Client,
  lane: Lane,
  body: string,
  id: string,
  options: {
    readonly takesLate: boolean;
    readonly pump: () => void;
    readonly trouble: string | undefined;
  },
  hear: (text: string, sent: Try) => boolean
): Try | undefined {
  const { connection, outside, rights } = client;
  if (connection === undefined) return undefined;
  const sent: Try = { id, at: nowOf(client), connection, isAnswered: false };
  lane.open = sent;
  outside.clock.setTimer(NO_ANSWER_MS, () => {
    if (lane.open !== sent) return;
    lane.open = undefined;
    pause(client, lane);
    if (options.trouble !== undefined) trouble(client, options.trouble);
    options.pump();
  });
  outside.call({ verb: lane.verb, connection, context: rights.context, body }, (text) => {
    if (client.isGone || client.connection !== connection) return;
    if (sent.isAnswered && client.flaw !== "takes in both answers") return;
    const isOpen = lane.open === sent;
    if (!isOpen && !options.takesLate && client.flaw !== "takes in both answers") return;
    sent.isAnswered = true;
    if (isOpen) lane.open = undefined;
    if (hear(text, sent)) settle(lane);
    else if (isOpen) pause(client, lane);
    options.pump();
  });
  return sent;
}

/** A refusal that names a wait, or that calls the request malformed. */
export function refusedBy(client: Client, lane: Lane, refusal: SessionCallRefusal): void {
  if (refusal.code === "unavailable") {
    nameWait(client, lane, refusal.retry_after_ms ?? LEAST_MS);
    return;
  }
  settle(lane);
  lane.waitsForBeat = true;
  if (client.unfit.has(lane.verb)) return;
  client.unfit.add(lane.verb);
  client.outside.tell({ kind: "call-unfit", call: lane.verb });
}

export function isTaken(client: Client, lane: Lane): void {
  client.unfit.delete(lane.verb);
}
