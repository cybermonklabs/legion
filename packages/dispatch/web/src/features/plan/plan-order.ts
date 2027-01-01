export interface PlanOrderRow {
  readonly key: string;
  readonly dependsOn: readonly string[];
}

export type PlanEntry<Row> =
  | { readonly kind: "cycle"; readonly rows: readonly Row[] }
  | { readonly kind: "row"; readonly row: Row };

export function planOrder<Row extends PlanOrderRow>(
  drawn: readonly Row[]
): readonly PlanEntry<Row>[] {
  const seen = new Set<string>();
  const nodes = drawn.filter((node) => {
    if (seen.has(node.key)) return false;
    seen.add(node.key);
    return true;
  });
  const at = new Map(nodes.map((node, index) => [node.key, index]));
  const needs = nodes.map((node) =>
    node.dependsOn.flatMap((key) => {
      const index = at.get(key);
      return index === undefined ? [] : [index];
    })
  );
  const reaches = nodes.map((_node, from) => {
    const found = new Set<number>();
    const walking = [...(needs[from] ?? [])];
    while (walking.length > 0) {
      const next = walking.pop();
      if (next === undefined || found.has(next)) continue;
      found.add(next);
      walking.push(...(needs[next] ?? []));
    }
    return found;
  });
  const groupOf = nodes.map((_node, index) => {
    let earliest = index;
    for (const other of reaches[index] ?? []) {
      if (other < earliest && reaches[other]?.has(index) === true) earliest = other;
    }
    return earliest;
  });
  const members = new Map<number, number[]>();
  groupOf.forEach((group, index) => {
    const held = members.get(group);
    if (held === undefined) members.set(group, [index]);
    else held.push(index);
  });
  const waitsOn = new Map<number, Set<number>>();
  const waitedOn = new Set<number>();
  needs.forEach((needed, index) => {
    const group = groupOf[index] ?? index;
    for (const one of needed) {
      const before = groupOf[one] ?? one;
      if (before === group) continue;
      const waiting = waitsOn.get(group) ?? new Set<number>();
      waiting.add(before);
      waitsOn.set(group, waiting);
      waitedOn.add(before);
    }
  });
  const entries: PlanEntry<Row>[] = [];
  const placed = new Set<number>();
  const place = (group: number): void => {
    if (placed.has(group)) return;
    placed.add(group);
    for (const before of [...(waitsOn.get(group) ?? [])].sort((one, other) => one - other)) {
      place(before);
    }
    const rows = (members.get(group) ?? []).flatMap((index) => {
      const node = nodes[index];
      return node === undefined ? [] : [node];
    });
    const alone = rows.length === 1 && (needs[group] ?? []).every((one) => one !== group);
    const first = rows[0];
    if (alone && first !== undefined) entries.push({ kind: "row", row: first });
    else entries.push({ kind: "cycle", rows });
  };
  for (const group of [...members.keys()].sort((one, other) => one - other)) {
    if (!waitedOn.has(group)) place(group);
  }
  return entries;
}
