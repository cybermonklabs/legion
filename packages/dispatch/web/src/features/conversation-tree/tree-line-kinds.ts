import { LINE_KINDS, type LineKind } from "./tree-lines";

const KIND_TAGS = [
  /^#(question|requirement|check)(?:[ \t]+|$)/u,
  /\s#(question|requirement|check)[ \t]?$/u,
];

const KIND_TYPING = /(^|\s)#([a-z]*)$/u;

export function readKindTag(
  text: string,
  allowed: readonly LineKind[]
): { readonly kind: LineKind; readonly rest: string } | undefined {
  for (const pattern of KIND_TAGS) {
    const found = pattern.exec(text);
    if (found === null) continue;
    const kind = found[1] as LineKind;
    if (!allowed.includes(kind)) continue;
    const at = found.index + found[0].indexOf("#");
    return { kind, rest: text.slice(0, at) + text.slice(found.index + found[0].length) };
  }
  return undefined;
}

export function kindsTyped(text: string, allowed: readonly LineKind[]): readonly LineKind[] {
  const typing = KIND_TYPING.exec(text);
  if (typing === null) return [];
  const start = typing[2] ?? "";
  return allowed.filter((kind) => kind !== "post" && kind.startsWith(start));
}

const OPTION_TAGS = [/^#option(?:[ \t]+|$)/u, /\s#option[ \t]?$/u];

export function readOptionTag(text: string): string | undefined {
  for (const pattern of OPTION_TAGS) {
    const found = pattern.exec(text);
    if (found === null) continue;
    const at = found.index + found[0].indexOf("#");
    return text.slice(0, at) + text.slice(found.index + found[0].length);
  }
  return undefined;
}

export function optionTyped(text: string): string | undefined {
  const typing = KIND_TYPING.exec(text);
  if (typing === null || !"option".startsWith(typing[2] ?? "")) return undefined;
  return text.slice(0, typing.index + (typing[1]?.length ?? 0));
}

export function placeOfKind(
  key: string,
  kind: LineKind,
  parentOf: (id: string) => string | null | undefined,
  kindsAt: (parent: string | null) => readonly LineKind[]
): "here" | { readonly parent: string | null; readonly after: string } | undefined {
  let parent = parentOf(key);
  if (parent === undefined) return undefined;
  if (kindsAt(parent).includes(kind)) return "here";
  const seen = new Set([key]);
  while (parent !== null && !seen.has(parent)) {
    seen.add(parent);
    const child: string = parent;
    parent = parentOf(child);
    if (parent === undefined) return undefined;
    if (kindsAt(parent).includes(kind)) return { after: child, parent };
  }
  return undefined;
}

export function kindsReachable(
  key: string,
  parentOf: (id: string) => string | null | undefined,
  kindsAt: (parent: string | null) => readonly LineKind[]
): readonly LineKind[] {
  return LINE_KINDS.filter((kind) => placeOfKind(key, kind, parentOf, kindsAt) !== undefined);
}
