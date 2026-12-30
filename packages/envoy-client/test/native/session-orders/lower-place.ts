import {
  decodeSessionReceiptAnswer,
  encodeSessionReceiptAnswer,
  type SessionPlace,
} from "@legion/contracts/envoy-native";
import { SESSION } from "../session-judge/context";
import type { ServiceState } from "../session-mail/types";
import type { World } from "./world";

const bytes = new TextEncoder();

/** @internal The record's place is that of before again, and the last answer on its way says so. */
function lowered(plain: ServiceState, place: SessionPlace): ServiceState {
  const last = plain.pending.at(-1);
  const record = plain.records.sessions.get(SESSION);
  if (last?.kind !== "delivery" || record === undefined) throw new Error("no receipt was answered");
  const answer = decodeSessionReceiptAnswer(last.frame.body);
  if (!("result" in answer)) throw new Error("the receipt was refused");
  const result = { ...answer.result, places: new Map([[SESSION, place]]) };
  const body = bytes.encode(encodeSessionReceiptAnswer({ ...answer, result }));
  return {
    ...plain,
    records: {
      ...plain.records,
      sessions: new Map(plain.records.sessions).set(SESSION, { ...record, place }),
    },
    pending: [...plain.pending.slice(0, -1), { ...last, frame: { ...last.frame, body } }],
  };
}

/** @internal The service loses the place that the receipt names, before it answers: another place is in its record again. */
export function servesLower(world: World, at: number): boolean {
  const before = world.service.place(SESSION);
  world.arrives(at);
  const isMoved = world.service.place(SESSION).seq > before.seq;
  if (!isMoved) return false;
  world.own.becomes(lowered(world.own.plain, before));
  world.judge.restored(world.store, before.seq);
  world.comes(world.ways.length - 1);
  return true;
}
