import { afterEach, expect } from "bun:test";
import { Bench } from "./role-bench";

const benches: Bench[] = [];
export const again = (list: readonly string[]) => list.map((name) => `${name}, maybe again`);
export const epochOf = (bench: Bench, role = "reviewer") => bench.service.role(role).epoch;
export const isFree = (bench: Bench) => bench.service.role("reviewer").hold === undefined;
export const isKept = (bench: Bench) => bench.service.role("reviewer").hold?.handedBack === false;
export const waits = (times: readonly number[]) =>
  times.slice(1).map((at, i) => Math.round((at - (times[i] ?? 0)) * 100) / 100);

export function newBench(): Bench {
  const bench = new Bench();
  benches.push(bench);
  return bench;
}

afterEach(() => {
  const made = benches.splice(0);
  for (const bench of made) bench.program?.crash();
  expect(made.flatMap(({ service }) => service.faults)).toEqual([]);
});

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
