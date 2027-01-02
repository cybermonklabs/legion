import { afterEach, expect } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import { Bench, OTHER_SESSION, SESSION } from "./role-bench";

export const THIRD_SESSION = `${SESSION.slice(0, -2)}98`;
export const FOURTH_SESSION = `${SESSION.slice(0, -2)}97`;
const benches: Bench[] = [];
export const LOST = "reviewer lost to ";
export const LOST_TO_B = `${LOST}${OTHER_SESSION}`;
export const HELD = "reviewer held";
export const PENDING = "reviewer pending";
export const SOFT = "claim reviewer soft";
export const HARD = "claim reviewer hard";
export const NAMELESS = '{"protocol":1,"result":"refused","reason":"held_by_other"}';
export const OWN_REFUSAL = encodeRoleClaimAnswer({
  result: "refused",
  reason: "held_by_other",
  holder: {
    session: SESSION,
    client_instance_id: "process-1",
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  },
});
export const forced = (epoch: bigint) => `${HARD} seen ${epoch}`;
export const losses = (heard: readonly string[]) => heard.filter((word) => word.startsWith(LOST));
export const again = (list: readonly string[]) => list.map((name) => `${name}, maybe again`);
export const epochOf = (bench: Bench, role = "reviewer") => bench.service.role(role).epoch;
export const holdOf = (bench: Bench) => bench.service.role("reviewer").hold;
export const told = (seconds: number, epoch?: bigint) => ({
  answer: {
    raw: encodeRoleLeaseRead({
      result: "unavailable",
      retry_after_ms: seconds * 1_000,
      ...(epoch === undefined ? {} : { holder_epoch: epoch }),
    }),
  },
});
export const isFree = (bench: Bench) => holdOf(bench) === undefined;
export const isKept = (bench: Bench) => holdOf(bench)?.handedBack === false;
export const waits = (times: readonly number[]) =>
  times.slice(1).map((at, i) => Math.round((at - (times[i] ?? 0)) * 100) / 100);

export function newBench(): Bench {
  const bench = new Bench();
  benches.push(bench);
  return bench;
}

export const runTo = (bench: Bench, second: number) => bench.run(second - bench.now);
export const free = (bench: Bench): void => {
  bench.service.role("reviewer").hold = undefined;
};

export function takeOver(bench: Bench, session = OTHER_SESSION): void {
  const { epoch } = bench.service.role("reviewer");
  bench.service.give("reviewer", session);
  bench.program.mail.push("reviewer", epoch);
}

afterEach(() => {
  const made = benches.splice(0);
  for (const bench of made) bench.program?.crash();
});

export async function idle(): Promise<Bench> {
  const bench = newBench();
  bench.start({ roles: [] });
  await bench.run(1);
  return bench.forgetAsked();
}

export function hiddenHolder(bench: Bench): void {
  bench.service.role("reviewer").hidden.add(THIRD_SESSION);
  bench.service.give("reviewer", THIRD_SESSION);
}

export async function held(...stored: readonly string[]): Promise<Bench> {
  const bench = newBench();
  bench.start();
  await bench.run(1);
  for (const name of stored) bench.service.store(name);
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", ...stored]);
  return bench.forgetAsked();
}

export async function heldWithOpen(...stored: readonly string[]): Promise<Bench> {
  const bench = newBench();
  bench.host = () => "open";
  bench.start();
  await bench.run(1);
  for (const name of stored) bench.service.store(name);
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", ...stored]);
  return bench.forgetAsked();
}
