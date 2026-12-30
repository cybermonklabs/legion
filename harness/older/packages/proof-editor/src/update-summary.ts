import * as Y from "yjs";

import { derivesAttribute, stampsAttribute, writesDefault } from "./sync-wire";

export interface UpdateSummary {
  insertsText: boolean;
  deletesText: boolean;
  changesFormatting: boolean;
  insertedText: string;
  exact: boolean;
}

interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  clock: number;
  character: string | undefined;
  format: string | undefined;
  update: number;
}

type AttributeSet =
  | { id: string; key: string; element: string | null }
  | { id: string; replaces: string };

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

function placeRuns(units: ReadonlyMap<string, Unit>): string[][] {
  interface Node {
    id: string;
    unit: Unit;
    prev: Node | undefined;
    next: Node | undefined;
    run: Run;
  }
  interface Run {
    head: Node | undefined;
    first: { update: number; clock: number };
  }
  const runs: Run[] = [];
  const placed = new Map<string, Node>();
  const inUpdates = (id: string | null): id is string => id !== null && units.has(id);
  const link = (id: string, unit: Unit, after: Node | undefined, run: Run): void => {
    const next = after === undefined ? run.head : after.next;
    const node: Node = { id, next, prev: after, run, unit };
    if (next !== undefined) next.prev = node;
    if (after === undefined) run.head = node;
    else after.next = node;
    placed.set(id, node);
  };
  const integrate = (id: string, unit: Unit): void => {
    const leftNode = inUpdates(unit.left) ? placed.get(unit.left) : undefined;
    if (leftNode !== undefined) {
      let after = leftNode;
      let at = leftNode.next;
      const passed = new Set<string>();
      const conflicting = new Set<string>();
      while (at !== undefined && at.id !== unit.right) {
        const other = at.unit;
        passed.add(at.id);
        conflicting.add(at.id);
        if (other.left === unit.left) {
          if (other.client < unit.client) {
            after = at;
            conflicting.clear();
          } else if (other.right === unit.right) {
            break;
          }
        } else if (other.left !== null && passed.has(other.left)) {
          if (!conflicting.has(other.left)) {
            after = at;
            conflicting.clear();
          }
        } else {
          break;
        }
        at = at.next;
      }
      link(id, unit, after, leftNode.run);
      return;
    }
    const rightNode = inUpdates(unit.right) ? placed.get(unit.right) : undefined;
    if (rightNode !== undefined) {
      link(id, unit, rightNode.prev, rightNode.run);
      return;
    }
    const run: Run = { first: { clock: unit.clock, update: unit.update }, head: undefined };
    runs.push(run);
    link(id, unit, undefined, run);
  };

  const order = [...units].sort(
    ([, left], [, right]) =>
      left.update - right.update || left.client - right.client || left.clock - right.clock
  );
  const waitingOn = new Map<string, [string, Unit][]>();
  const deferred = new Set<string>();
  const waitsFor = (unit: Unit): string | undefined => {
    if (inUpdates(unit.left) && !placed.has(unit.left)) return unit.left;
    if (inUpdates(unit.right) && !placed.has(unit.right)) return unit.right;
    return undefined;
  };
  const take = (entry: [string, Unit]): void => {
    const ready: [string, Unit][] = [entry];
    while (ready.length > 0) {
      const next = ready.pop() as [string, Unit];
      const waits = waitsFor(next[1]);
      if (waits !== undefined) {
        deferred.add(next[0]);
        const held = waitingOn.get(waits);
        if (held === undefined) waitingOn.set(waits, [next]);
        else held.push(next);
        continue;
      }
      deferred.delete(next[0]);
      integrate(...next);
      ready.push(...(waitingOn.get(next[0]) ?? []));
      waitingOn.delete(next[0]);
    }
  };
  for (const entry of order) {
    if (placed.has(entry[0])) continue;
    take(entry);
  }
  for (const [id, unit] of order) {
    if (!deferred.has(id) || placed.has(id)) continue;
    deferred.delete(id);
    integrate(id, unit);
  }

  return runs
    .sort(
      (left, right) =>
        left.first.update - right.first.update || left.first.clock - right.first.clock
    )
    .map((run) => {
      const ids: string[] = [];
      for (let node = run.head; node !== undefined; node = node.next) ids.push(node.id);
      return ids;
    });
}

export function summarizeUpdates(updates: readonly Uint8Array[]): UpdateSummary {
  const units = new Map<string, Unit>();
  const carried = new Set<string>();
  const deleted = new Set<string>();
  const attributes: AttributeSet[] = [];
  updates.forEach((update, index) => {
    const { structs, ds } = Y.decodeUpdate(update);
    for (const [client, ranges] of ds.clients) {
      for (const { clock, len } of ranges) {
        for (let offset = 0; offset < len; offset += 1) {
          deleted.add(idOf(client, clock + offset));
        }
      }
    }
    for (const struct of structs) {
      if (struct instanceof Y.Skip) {
        continue;
      }
      const { client, clock } = struct.id;
      for (let offset = 0; offset < struct.length; offset += 1) {
        carried.add(idOf(client, clock + offset));
      }
      if (!(struct instanceof Y.Item)) {
        continue;
      }
      if (struct.parentSub !== null || struct.content instanceof Y.ContentAny) {
        const id = idOf(client, clock);
        if (struct.origin !== null) {
          attributes.push({ id, replaces: idOf(struct.origin.client, struct.origin.clock) });
        } else if (
          struct.parentSub !== null &&
          !writesDefault(undefined, struct.parentSub, struct.content.getContent()[0])
        ) {
          const parent: unknown = struct.parent;
          attributes.push({
            element: parent instanceof Y.ID ? idOf(parent.client, parent.clock) : null,
            id,
            key: struct.parentSub,
          });
        }
        continue;
      }
      const text = struct.content instanceof Y.ContentString ? struct.content.str : undefined;
      const format = struct.content instanceof Y.ContentFormat ? struct.content.key : undefined;
      for (let offset = 0; offset < struct.length; offset += 1) {
        const id = idOf(client, clock + offset);
        if (struct.content instanceof Y.ContentDeleted) {
          deleted.add(id);
        }
        if (units.has(id)) {
          continue;
        }
        const origin = struct.origin;
        units.set(id, {
          character: text?.[offset],
          client,
          clock: clock + offset,
          format,
          left:
            offset > 0
              ? idOf(client, clock + offset - 1)
              : origin === null
                ? null
                : idOf(origin.client, origin.clock),
          right:
            struct.rightOrigin === null
              ? null
              : idOf(struct.rightOrigin.client, struct.rightOrigin.clock),
          update: index,
        });
      }
    }
  });

  let changesFormatting = false;
  let deletesText = false;
  let exact = true;
  const runs = placeRuns(units).map((ids) => ids.filter((id) => !deleted.has(id)));
  for (const ids of runs) {
    const formats = new Map<string, number>();
    for (const id of ids) {
      const key = units.get(id)?.format;
      if (key !== undefined) {
        formats.set(key, (formats.get(key) ?? 0) + 1);
      }
    }
    if ([...formats.values()].includes(1)) {
      changesFormatting = true;
    }
  }
  const insertedText = runs
    .map((ids) => ids.map((id) => units.get(id)?.character ?? "").join(""))
    .filter((text) => text.length > 0)
    .join("\n");

  const replaced = new Set<string>();
  for (const set of attributes) {
    if ("replaces" in set) {
      replaced.add(set.replaces);
    }
    if (deleted.has(set.id)) {
      continue;
    }
    if ("replaces" in set) {
      if (!carried.has(set.replaces)) {
        exact = false;
      }
      continue;
    }
    if (set.element === null || carried.has(set.element) || stampsAttribute(set.key)) {
      continue;
    }
    if (derivesAttribute(undefined, set.key)) {
      exact = false;
    } else {
      changesFormatting = true;
    }
  }

  for (const id of deleted) {
    if (!carried.has(id) && !replaced.has(id)) {
      deletesText = true;
      exact = false;
      break;
    }
  }
  return {
    changesFormatting,
    deletesText,
    exact,
    insertedText,
    insertsText: insertedText.length > 0,
  };
}

export function summarizeUpdate(update: Uint8Array): UpdateSummary {
  return summarizeUpdates([update]);
}
