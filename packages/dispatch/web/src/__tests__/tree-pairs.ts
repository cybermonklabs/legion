export const TREE_PAIR_KINDS: Readonly<Record<string, readonly string[]>> = {
  "ReferenceTarget.name": ["constraint", "interaction", "lens", "lens_kind", "risk"],
};

export function pairField(pair: string): string {
  return pair.slice(pair.indexOf(".") + 1);
}

export const TREE_HOLDERS: Readonly<Record<string, readonly string[]>> = {
  answer: ["asks", "entries"],
  description: ["options", "priorities"],
  label: ["options"],
  name: ["description_references", "linked_from", "links", "targets"],
  reference: ["constraints", "sources"],
  title: ["rows"],
  value: ["constraints"],
  verdict: ["lens", "lenses"],
  words: ["kind", "lens_kinds"],
};
