import { compareTimestamps } from "../../web/src/lib/timestamps";
import type { LinkCounts, LinkSource } from "./production";

export const FIRST_STAND_IN = "ACME";

export const PRIVATE_STAND_IN = "ACMEPRIV";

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

const MADE_PRIVATE_DOCUMENT = `made:${PRIVATE_STAND_IN}`;

export interface PrivateSources {
  readonly sources: readonly LinkSource[];
  readonly counts: LinkCounts;
}

export function withPrivateDocument(
  sources: readonly LinkSource[],
  counts: LinkCounts
): PrivateSources {
  const blocks = counts["document block"] ?? {};
  return {
    counts: {
      ...counts,
      "document block": { ...blocks, [PRIVATE_STAND_IN]: (blocks[PRIVATE_STAND_IN] ?? 0) + 1 },
    },
    sources: [
      ...sources,
      {
        document: undefined,
        key: MADE_PRIVATE_DOCUMENT,
        links: { "document block": 1 },
        newest: new Date(0).toISOString(),
        own: false,
        project: PRIVATE_STAND_IN,
      },
    ],
  };
}

export function madeDocumentBlocks(source: Pick<LinkSource, "key">): number | undefined {
  return source.key === MADE_PRIVATE_DOCUMENT ? 1 : undefined;
}

export function isOwnSpec(source: Pick<LinkSource, "key" | "own">): boolean {
  return source.own && /^dispatch:\/\/[^/]+\/spec$/.test(source.key);
}

export function withoutSpecAttachment(sources: readonly LinkSource[]): LinkSource[] {
  return sources.map((source) => {
    if (!isOwnSpec(source)) return source;
    const { "attached document": _, ...links } = source.links;
    return { ...source, links };
  });
}

export interface SeedEntry extends LinkSource {
  readonly production: Record<string, number>;
  readonly blocks: number;
}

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

export interface KindCount {
  readonly production: number;
  readonly before: number;
  readonly after: number;
  readonly added: number;
  readonly verdict: "met" | "short";
}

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
