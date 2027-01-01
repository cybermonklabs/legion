import type { SessionListLacks } from "@legion/contracts/envoy-native";
import type { SessionNews } from "./types";

const OTHERS = "";

/** @internal The projects of which mail can be missing: those that no list under rights with them has made good yet, the same as the
 * host has saved them, those that have been made good and that the host has not heard of, and those that the host has heard to be lost. */
export interface Lacking {
  readonly open: ReadonlySet<string>;
  readonly saved: ReadonlySet<string>;
  readonly due: readonly string[];
  readonly lost: ReadonlySet<string>;
}

export const NOTHING_LACKING: Lacking = {
  open: new Set(),
  saved: new Set(),
  due: [],
  lost: new Set(),
};

/** @internal `good` are the projects of the own rights, where the list of this answer stands under those. */
export function lacksHeard(
  { open, saved, due, lost }: Lacking,
  lacks: SessionListLacks | undefined,
  good: readonly string[] | undefined
): Lacking {
  const all = new Set([...open, ...(lacks?.projects ?? []), ...(lacks?.others ? [OTHERS] : [])]);
  const back =
    good === undefined ? [] : [...all].filter((one) => one === OTHERS || good.includes(one));
  return {
    saved,
    lost,
    open: new Set([...all].filter((one) => !back.includes(one))),
    due: [...due, ...back],
  };
}

/** @internal A change of the rights takes a project and gives it back. The host hears of that in lines of its own: one that the project
 * is lost, then one that it is back, or one without times where it has given no record of projects. */
export function lacksSaved(
  { open, saved, due, lost: before }: Lacking,
  { notices = [], projectRecord }: SessionNews
): { readonly lacking: Lacking; readonly faults: readonly string[] } {
  const faults: string[] = [];
  const left = [...due];
  const lost = new Set(before);
  for (const { kind, project = OTHERS, since, until = Infinity } of notices) {
    const at = left.indexOf(project);
    if (kind === "project-lost") lost.add(project);
    if (kind === "project-lost" || since === undefined || (at === -1 && lost.delete(project)))
      continue;
    if (at === -1 || (kind === "project-back") !== (project !== OTHERS))
      faults.push("projects: the host hears that mail can be missing, and no answer has said so");
    else left.splice(at, 1);
    if (since > until)
      faults.push("projects: mail is missing from a time that comes after its end");
  }
  if (notices.length > 0 && projectRecord === undefined)
    faults.push("projects: the host hears of a project, and its record is not in the same write");
  return {
    lacking: { open, lost, due: left, saved: projectRecord === undefined ? saved : open },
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
