import type { SessionListLacks } from "@legion/contracts/envoy-native";
import type { SessionNews } from "./types";

/** @internal The service names no project that the caller may not see. */
const OTHERS = "";

/** @internal The projects of which mail can be missing: those that no list under rights with them has made good yet, the same as the
 * host has saved them, and those that have been made good and that the host has not heard of. */
export interface Lacking {
  readonly open: ReadonlySet<string>;
  readonly saved: ReadonlySet<string>;
  readonly due: readonly string[];
}

export const NOTHING_LACKING: Lacking = { open: new Set(), saved: new Set(), due: [] };

/** @internal `good` are the projects of the own rights, where the list of this answer stands under those. */
export function lacksHeard(
  { open, saved, due }: Lacking,
  lacks: SessionListLacks | undefined,
  good: readonly string[] | undefined
): Lacking {
  const all = new Set([...open, ...(lacks?.projects ?? []), ...(lacks?.others ? [OTHERS] : [])]);
  const back =
    good === undefined ? [] : [...all].filter((one) => one === OTHERS || good.includes(one));
  return {
    saved,
    open: new Set([...all].filter((one) => !back.includes(one))),
    due: [...due, ...back],
  };
}

export function lacksSaved(
  { open, saved, due }: Lacking,
  { notices = [], projectRecord }: SessionNews
): { readonly lacking: Lacking; readonly faults: readonly string[] } {
  const faults: string[] = [];
  const left = [...due];
  for (const { kind, project = OTHERS, since = 0, until = Infinity } of notices) {
    const at = left.indexOf(project);
    if (at === -1 || (kind === "project-back") !== (project !== OTHERS))
      faults.push("projects: the host hears that mail can be missing, and no answer has said so");
    else left.splice(at, 1);
    if (since > until)
      faults.push("projects: mail is missing from a time that comes after its end");
  }
  if (notices.length > 0 && projectRecord === undefined)
    faults.push("projects: the host hears of a project, and its record is not in the same write");
  return {
    lacking: { open, due: left, saved: projectRecord === undefined ? saved : open },
    faults,
  };
}

export const lacksUntold = ({ due, open, saved }: Lacking): readonly string[] => [
  ...(due.length > 0
    ? ["projects: the host never hears that mail of a project can be missing"]
    : []),
  ...([...open].some((one) => !saved.has(one))
    ? ["projects: the host never saves that mail of a project is missing"]
    : []),
];
