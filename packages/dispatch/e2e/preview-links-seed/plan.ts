/** The seeder's plan for each stand-in: the fixed map of production's projects to stand-in
 *  projects, production's counts under it, the sources a stand-in still lacks, and each count
 *  against production's once the seeder has written. */
import { compareTimestamps } from "../../web/src/lib/timestamps";
import type { LinkCounts, LinkSource } from "./production";

/** The stand-in of the first key's project. */
export const FIRST_STAND_IN = "ACME";

/** The private stand-in project, whose key the preview's Job names. */
export const PRIVATE_STAND_IN = "ACMEPRIV";

/** The stand-ins of the other projects, in order of their counts of links. */
const OTHER_STAND_INS: readonly string[] = [
  "BETA",
  "GAMMA",
  "DELTA",
  "EPSILON",
  "ZETA",
  "ETA",
  "THETA",
  "IOTA",
  "KAPPA",
  "LAMBDA",
];

/** The fixed map of production's projects to their stand-ins: `first` to `ACME`, the project with
 *  the most links after it to the private `ACMEPRIV`, and each other, by its count of links and
 *  then its key, to the next name. A source of no project stays of none. */
export function standInProjects(
  first: string,
  counts: Readonly<Record<string, number>>
): Record<string, string> {
  const others = Object.keys(counts)
    .filter((project) => project !== first && project !== "-")
    .sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0) || (a < b ? -1 : a > b ? 1 : 0));
  const map: Record<string, string> = { "-": "-", [first]: FIRST_STAND_IN };
  others.forEach((project, index) => {
    map[project] =
      index === 0
        ? PRIVATE_STAND_IN
        : (OTHER_STAND_INS[index - 1] ?? `STANDIN${index - OTHER_STAND_INS.length}`);
  });
  return map;
}

/** `counts` with each project named by its stand-in. */
export function countsUnder(counts: LinkCounts, map: Readonly<Record<string, string>>): LinkCounts {
  const named: LinkCounts = {};
  for (const [kind, projects] of Object.entries(counts)) {
    const row: Record<string, number> = {};
    for (const [project, count] of Object.entries(projects)) {
      const standIn = map[project] ?? project;
      row[standIn] = (row[standIn] ?? 0) + count;
    }
    named[kind] = row;
  }
  return named;
}

/** A source the seeder writes: production's source under its stand-in project, the links of each
 *  kind it writes of it, and how many blocks a document it writes holds. */
export interface SeedEntry extends LinkSource {
  readonly production: Record<string, number>;
  readonly blocks: number;
}

/** The sources to write so the preview's counts (`preview`) reach production's (`production`),
 *  both by stand-in project, oldest first: each of `sources` written with as many of its links of
 *  each kind as the preview still lacks of that kind and project, newest sources taken first, so
 *  the newest stand in where production's do. `blocks` answers a source document's count of
 *  blocks on production. */
export function seedPlan(
  sources: readonly LinkSource[],
  production: LinkCounts,
  preview: LinkCounts,
  blocks: (source: LinkSource) => number = () => 0
): SeedEntry[] {
  const short = new Map<string, number>();
  for (const [kind, projects] of Object.entries(production)) {
    for (const [project, count] of Object.entries(projects)) {
      const lacking = count - (preview[kind]?.[project] ?? 0);
      if (lacking > 0) short.set(`${kind}\n${project}`, lacking);
    }
  }
  const plan: SeedEntry[] = [];
  for (const source of [...sources].sort((a, b) => compareTimestamps(b.newest, a.newest))) {
    const links: Record<string, number> = {};
    for (const [kind, count] of Object.entries(source.links)) {
      const slot = `${kind}\n${source.project}`;
      const taken = Math.min(count, short.get(slot) ?? 0);
      if (taken === 0) continue;
      links[kind] = taken;
      short.set(slot, (short.get(slot) ?? 0) - taken);
    }
    if (Object.keys(links).length === 0) continue;
    plan.push({ ...source, blocks: blocks(source), links, production: source.links });
  }
  return plan.sort((a, b) => compareTimestamps(a.newest, b.newest));
}

/** One source kind's counts in one stand-in project, and whether the preview holds production's. */
export interface KindCount {
  readonly production: number;
  readonly before: number;
  readonly after: number;
  readonly added: number;
  readonly verdict: "met" | "short";
}

/** Each source kind's counts in each stand-in project that production or the preview holds:
 *  production's, the preview's before and after, what the seeder added, and `met` where the
 *  preview holds at least production's. */
export function compareCounts(
  production: LinkCounts,
  before: LinkCounts,
  after: LinkCounts
): Record<string, Record<string, KindCount>> {
  const rows: Record<string, Record<string, KindCount>> = {};
  const kinds = new Set([...Object.keys(production), ...Object.keys(after)]);
  for (const kind of [...kinds].sort()) {
    const projects = new Set([
      ...Object.keys(production[kind] ?? {}),
      ...Object.keys(after[kind] ?? {}),
    ]);
    const row: Record<string, KindCount> = {};
    for (const project of [...projects].sort()) {
      const wanted = production[kind]?.[project] ?? 0;
      const held = before[kind]?.[project] ?? 0;
      const now = after[kind]?.[project] ?? 0;
      row[project] = {
        added: now - held,
        after: now,
        before: held,
        production: wanted,
        verdict: now >= wanted ? "met" : "short",
      };
    }
    rows[kind] = row;
  }
  return rows;
}
