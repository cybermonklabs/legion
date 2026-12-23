import type { PairBuild, PairSeats } from "./acceptance/inbox-thread-parity-compare";

/** The candidate's page judged against the frozen base's, the candidate in the first browser. */
export const CANDIDATE_BASE: PairSeats = { selected: "a", control: "b", first: "selected" };
/** The frozen base against itself, as the identical-build calibration measures it. */
export const BASE_BASE: PairSeats = { selected: "b", control: "b", first: "selected" };

const PAIRINGS: Record<string, readonly [PairBuild, PairBuild]> = {
  ab: ["a", "b"],
  bb: ["b", "b"],
  aa: ["a", "a"],
};

/** The pairing the equal-delivery rows run: `DISPATCH_E2E_THREAD_PAIRING` names the selected
 *  page's build, then its partner's (`ab`, `bb` or `aa`; `ab` where unset), and
 *  `DISPATCH_E2E_THREAD_FIRST` the page in the first browser (`selected` or `control`; `selected`
 *  where unset). A launch runs every pairing with each page first in half its pairs
 *  (`acceptance/inbox-thread-parity-job.sh`). */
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

/** The seat, 0 for the first browser, of the pair's selected page (role 0) or control page (1). */
export function seatOf(seats: PairSeats, role: 0 | 1): 0 | 1 {
  return (seats.first === "selected") === (role === 0) ? 0 : 1;
}
