import { type Ask, type Endpoint, segmentOf, taken } from "./endpoint";
import * as agentMessages from "./endpoints/agent-messages";
import * as agents from "./endpoints/agents";
import * as issueTabs from "./endpoints/issue-tabs";
import * as issueThreads from "./endpoints/issue-threads";
import * as issues from "./endpoints/issues";
import * as search from "./endpoints/search";
import * as shell from "./endpoints/shell";
import * as threads from "./endpoints/threads";

const PARAMETER = /^\{[^{}]+\}$/u;
const NO_LITERAL = "\u0000";
const LITERAL_READS: readonly ((part: string) => string)[] = [(part) => part, segmentOf];
const SHARED_DIRECTORY = "e2e/fake/endpoints";

export const SHARED_MODULES: Readonly<Record<string, object>> = {
  "agent-messages.ts": agentMessages,
  "agents.ts": agents,
  "issue-tabs.ts": issueTabs,
  "issue-threads.ts": issueThreads,
  "issues.ts": issues,
  "search.ts": search,
  "shell.ts": shell,
  "threads.ts": threads,
};

interface SharedName {
  readonly name: string;
  readonly file: string;
  readonly group: readonly Endpoint[] | undefined;
}

function askAt(method: string, segments: readonly (string | undefined)[]): Ask {
  const path = segments.map((segment) => encodeURIComponent(segment ?? NO_LITERAL)).join("/");
  return { body: null, headers: new Headers(), method, path, query: new URLSearchParams() };
}

function literalOf(part: string | undefined): string | undefined {
  return part === undefined || PARAMETER.test(part) ? undefined : part;
}

function takesEvery(first: Endpoint, second: Endpoint): boolean {
  const mine = first.path.split("/");
  const parts = second.path.split("/");
  if (first.method !== second.method || mine.length !== parts.length) return false;
  if (
    parts.some(
      (part, index) => literalOf(part) === undefined && literalOf(mine[index]) !== undefined
    )
  ) {
    return false;
  }
  return LITERAL_READS.some((read) => {
    const ask = askAt(
      second.method,
      parts.map((part) => {
        const literal = literalOf(part);
        return literal === undefined ? undefined : read(literal);
      })
    );
    return taken(second, ask) && taken(first, ask);
  });
}

function overlaps(first: Endpoint, second: Endpoint): boolean {
  const mine = first.path.split("/");
  const theirs = second.path.split("/");
  if (first.method !== second.method || mine.length !== theirs.length) return false;
  return LITERAL_READS.some((read) => {
    const ask = askAt(
      first.method,
      mine.map((part, index) => {
        const literal = literalOf(part) ?? literalOf(theirs[index]);
        return literal === undefined ? undefined : read(literal);
      })
    );
    return taken(first, ask) && taken(second, ask);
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

function namesIn(file: string, exported: unknown, names: Map<Endpoint, SharedName[]>): void {
  for (const [name, value] of Object.entries(exported as object)) {
    const group = Array.isArray(value) ? (value as Endpoint[]) : undefined;
    for (const member of group ?? [value]) {
      if (typeof member !== "object" || member === null) continue;
      const endpoint = member as Endpoint;
      names.set(endpoint, [...(names.get(endpoint) ?? []), { file, group, name }]);
    }
  }
}

function sharedNames(): Map<Endpoint, SharedName[]> {
  const names = new Map<Endpoint, SharedName[]>();
  for (const [file, exported] of Object.entries(SHARED_MODULES)) namesIn(file, exported, names);
  return names;
}

function spreadAround(endpoints: readonly Endpoint[], group: readonly Endpoint[], at: number) {
  return endpoints.some(
    (_, start) =>
      group.length > 0 &&
      start <= at &&
      at < start + group.length &&
      group.every((member, index) => endpoints[start + index] === member)
  );
}

function hiddenMessage(
  endpoints: readonly Endpoint[],
  [hiderAt, hiddenAt]: readonly [number, number],
  names: Map<Endpoint, SharedName[]>,
  scenario: string | undefined
): string {
  const own = scenario === undefined ? "the scenario itself" : `scenario ${scenario} itself`;
  const describe = (at: number) => {
    const endpoint = endpoints[at] as Endpoint;
    const shared = names.get(endpoint) ?? [];
    const origin =
      shared.length === 0
        ? `listed by ${own}`
        : `of ${shared.map(({ file, name }) => `${name} (${SHARED_DIRECTORY}/${file})`).join(", ")}`;
    return `${endpoint.method} ${endpoint.path} (entry ${at + 1} of the scenario's endpoints, ${origin})`;
  };
  const spread = [hiderAt, hiddenAt]
    .flatMap((at) => (names.get(endpoints[at] as Endpoint) ?? []).map((shared) => ({ at, shared })))
    .find(
      ({ at, shared }) => shared.group !== undefined && spreadAround(endpoints, shared.group, at)
    )?.shared.name;
  const advice =
    spread === undefined
      ? "Remove one of the two."
      : "To answer with the scenario's own endpoint in place of the shared one on purpose, list " +
        `it only through ...replacing(${spread}, <own endpoint>) in place of ...${spread}; ` +
        "otherwise remove one of the two.";
  return (
    `${describe(hiddenAt)} never answers: ${describe(hiderAt)} comes before it and takes every ` +
    `request it would. ${advice}`
  );
}

export function hiddenEndpoints(endpoints: readonly Endpoint[], scenario?: string): string[] {
  const found: string[] = [];
  let names: Map<Endpoint, SharedName[]> | undefined;
  for (const [at, second] of endpoints.entries()) {
    if (endpoints.indexOf(second) !== at) continue;
    const hiderAt = endpoints
      .slice(0, at)
      .findIndex((earlier) => earlier !== second && takesEvery(earlier, second));
    if (hiderAt === -1) continue;
    names ??= sharedNames();
    found.push(hiddenMessage(endpoints, [hiderAt, at], names, scenario));
  }
  return found;
}
