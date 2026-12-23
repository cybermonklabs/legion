import { readForms } from "./forms";
import { readLifetimes } from "./lifetime";
import { readProgram } from "./program";
import { readTrees } from "./trees";
import type { TreeKind } from "./walk";

export type ItemKind = TreeKind | "form" | "lifetime";

export interface CensusItem {
  readonly key: string;
  readonly host: string;
  readonly mount: string;
  readonly kind: ItemKind;
  readonly expression: string;
  readonly at: readonly string[];
  readonly above: readonly string[];
  readonly detail: string;
}

export interface Census {
  readonly items: readonly CensusItem[];
  readonly unread: readonly string[];
}

const SEPARATOR = " | ";

export function itemKey(host: string, mount: string, kind: ItemKind, expression: string): string {
  const parts = [host, mount, kind];
  if (parts.some((part) => part.includes(SEPARATOR))) {
    throw new Error(`the census cannot key "${parts.join('", "')}": a part holds "${SEPARATOR}"`);
  }
  return [...parts, expression.replace(/\s+/g, " ").trim()].join(SEPARATOR);
}

export function keyParts(key: string): {
  host: string;
  mount: string;
  kind: string;
  expression: string;
} {
  const [host = "", mount = "", kind = "", ...expression] = key.split(SEPARATOR);
  return { expression: expression.join(SEPARATOR), host, kind, mount };
}

interface Found {
  readonly host: string;
  readonly mount: string;
  readonly kind: ItemKind;
  readonly expression: string;
  readonly at: string;
  readonly mounts: readonly string[];
  readonly detail: string;
}

export function composerCensus(root: string): Census {
  const trees = readTrees(readProgram(root));
  const found: Found[] = [
    ...trees.items.map((item) => ({ ...item, detail: "" })),
    ...readForms(trees).map((form) => ({
      ...form,
      detail: `layout: ${form.why}`,
      kind: "form" as const,
    })),
    ...readLifetimes(trees).map((item) => ({
      ...item,
      detail: `ended by ${item.reloads.join("; ")}`,
      kind: "lifetime" as const,
    })),
  ];
  const byKey = new Map<string, CensusItem & { at: string[]; above: string[] }>();
  for (const item of found) {
    const key = itemKey(item.host, item.mount, item.kind, item.expression);
    const known = byKey.get(key);
    if (known === undefined) {
      byKey.set(key, {
        above: [...item.mounts],
        at: [item.at],
        detail: item.detail,
        expression: keyParts(key).expression,
        host: item.host,
        key,
        kind: item.kind,
        mount: item.mount,
      });
      continue;
    }
    if (!known.at.includes(item.at)) known.at.push(item.at);
    for (const mount of item.mounts) if (!known.above.includes(mount)) known.above.push(mount);
  }
  return { items: [...byKey.values()], unread: trees.unread };
}
