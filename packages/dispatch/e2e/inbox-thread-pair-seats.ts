import type { PairBuild, PairSeats } from "./acceptance/inbox-thread-parity-compare";

export const CANDIDATE_BASE: PairSeats = { selected: "a", control: "b", first: "selected" };
export const BASE_BASE: PairSeats = { selected: "b", control: "b", first: "selected" };

const PAIRINGS: Record<string, readonly [PairBuild, PairBuild]> = {
  ab: ["a", "b"],
  bb: ["b", "b"],
  aa: ["a", "a"],
};

export function pairSeatsOf(env: Record<string, string | undefined>): PairSeats {
  const pairing = env.DISPATCH_E2E_THREAD_PAIRING ?? "ab";
  const builds = PAIRINGS[pairing];
  if (builds === undefined)
    throw new Error(`DISPATCH_E2E_THREAD_PAIRING is ab, bb or aa, not ${pairing}`);
  const first = env.DISPATCH_E2E_THREAD_FIRST ?? "selected";
  if (first !== "selected" && first !== "control")
    throw new Error(`DISPATCH_E2E_THREAD_FIRST is selected or control, not ${first}`);
  return { selected: builds[0], control: builds[1], first };
}

export function seatOf(seats: PairSeats, role: 0 | 1): 0 | 1 {
  return (seats.first === "selected") === (role === 0) ? 0 : 1;
}
