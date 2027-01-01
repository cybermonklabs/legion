import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { heartbeatFence } from "../../src/native/session";
import { known, list, page, Rig, STORED, saveAll, session, under, zero } from "./session-bench";

export const own = { ...under, context_id: "a".repeat(64) };
export const other = "b".repeat(64);
export const third = "d".repeat(64);

export const stored = (list_seq: bigint, topics: readonly string[] = []) => ({
  ...STORED,
  list: { ...list, list_seq, topics },
});
export const changed = (list_seq: bigint, context_id = other, topics: readonly string[] = []) => ({
  status: "changed",
  context_id,
  list: { ...list, list_seq, topics },
});

export const wish = {
  kind: "changes",
  changes: [{ id: "x", topic: "T", kind: "follow" }],
} as const;

export const signIns = (rig: Rig) => rig.acts.filter((act) => act.kind === "sign-in-again").length;

export const signedIn = (rig: Rig) => rig.event({ kind: "signed-in-again" }).run();

export function running(): Rig {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", STORED);
  rig.answer("mail", page());
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
  saveAll(rig);
  return rig;
}

export function hear(
  rig: Rig,
  list_seq: bigint | null,
  rest: Partial<Extract<HeartbeatMail, { readonly state: "known" }>> = {}
): Rig {
  const mail = { ...known(), list_seq, ...rest };
  return rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
}

export function contended(
  second = other,
  topics: readonly string[] = [],
  from: Rig = running()
): Rig {
  const rig = hear(from, 2n).answer("list", changed(2n));
  signedIn(rig).answer("list", stored(3n));
  saveAll(rig);
  hear(rig.advance(1_000), 4n).answer("list", changed(4n, second, topics));
  saveAll(rig);
  return rig;
}
