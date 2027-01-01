import { readdirSync } from "node:fs";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

import { type Endpoint, segmentOf } from "./endpoint";

const PARAMETER = /^\{[^{}]+\}$/u;
const SHARED_DIRECTORY = "e2e/fake/endpoints";
const SHARED = fileURLToPath(new URL("./endpoints/", import.meta.url));

interface SharedName {
  readonly name: string;
  readonly file: string;
  readonly group: boolean;
}

function segmentsMeet(
  first: Endpoint,
  second: Endpoint,
  meet: (mine: string, theirs: string) => boolean
): boolean {
  const mine = first.path.split("/");
  const theirs = second.path.split("/");
  return (
    first.method === second.method &&
    mine.length === theirs.length &&
    mine.every((part, index) => meet(part, theirs[index] ?? ""))
  );
}

function takesEvery(first: Endpoint, second: Endpoint): boolean {
  return segmentsMeet(first, second, (mine, theirs) =>
    PARAMETER.test(mine)
      ? theirs !== ""
      : !PARAMETER.test(theirs) && segmentOf(mine) === segmentOf(theirs)
  );
}

function overlaps(first: Endpoint, second: Endpoint): boolean {
  return segmentsMeet(first, second, (mine, theirs) => {
    if (PARAMETER.test(mine)) return theirs !== "";
    if (PARAMETER.test(theirs)) return mine !== "";
    return segmentOf(mine) === segmentOf(theirs);
  });
}

export function replacing(group: readonly Endpoint[], ...own: readonly Endpoint[]): Endpoint[] {
  for (const mine of own) {
    if (!group.some((shared) => overlaps(mine, shared))) {
      throw new Error(
        `replacing: ${mine.method} ${mine.path} takes no request an endpoint of the group takes, ` +
          "so it replaces nothing; list it beside the group instead"
      );
    }
  }
  return [...own, ...group.filter((shared) => !own.some((mine) => takesEvery(mine, shared)))];
}

function sharedNames(): Map<Endpoint, SharedName[]> {
  const load = createRequire(import.meta.url);
  const names = new Map<Endpoint, SharedName[]>();
  const files = readdirSync(SHARED)
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".test.ts"))
    .sort();
  for (const file of files) {
    const exported = load(`${SHARED}${file}`) as Record<string, unknown>;
    for (const [name, value] of Object.entries(exported)) {
      const group = Array.isArray(value);
      for (const member of group ? value : [value]) {
        if (typeof member !== "object" || member === null) continue;
        const endpoint = member as Endpoint;
        names.set(endpoint, [...(names.get(endpoint) ?? []), { file, group, name }]);
      }
    }
  }
  return names;
}

function hiddenMessage(
  first: Endpoint,
  second: Endpoint,
  names: Map<Endpoint, SharedName[]>,
  scenario: string | undefined
): string {
  const own = scenario === undefined ? "the scenario itself" : `scenario ${scenario} itself`;
  const origin = (endpoint: Endpoint) => {
    const shared = names.get(endpoint) ?? [];
    if (shared.length === 0) return `listed by ${own}`;
    return `of ${shared.map(({ file, name }) => `${name} (${SHARED_DIRECTORY}/${file})`).join(", ")}`;
  };
  const group = [first, second]
    .flatMap((endpoint) => names.get(endpoint) ?? [])
    .find((shared) => shared.group)?.name;
  const advice =
    group === undefined
      ? "Remove one of the two."
      : `To answer with a scenario's own endpoint in place of one of ${group}, list ` +
        `...replacing(${group}, <own endpoint>) where the scenario lists ...${group}; ` +
        "otherwise remove one of the two.";
  return (
    `${second.method} ${second.path} ${origin(second)} never answers: ` +
    `${first.method} ${first.path} ${origin(first)} comes before it in the scenario's ` +
    `endpoints and takes every request it would. ${advice}`
  );
}

export function hiddenEndpoints(endpoints: readonly Endpoint[], scenario?: string): string[] {
  const found = new Set<string>();
  let names: Map<Endpoint, SharedName[]> | undefined;
  for (const [at, second] of endpoints.entries()) {
    const first = endpoints
      .slice(0, at)
      .find((earlier) => earlier !== second && takesEvery(earlier, second));
    if (first === undefined) continue;
    names ??= sharedNames();
    found.add(hiddenMessage(first, second, names, scenario));
  }
  return [...found];
}
