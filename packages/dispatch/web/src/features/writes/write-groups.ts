import { hashKey, type MutationKey } from "@tanstack/react-query";

import { kindNamed } from "./write-kind";
import type { Write } from "./write-rows";

const NO_WRITES: readonly Write[] = Object.freeze([]);

export type WritePick =
  | { readonly every: true }
  | { readonly id: number }
  | { readonly key: string }
  | { readonly pressedKey: string }
  | { readonly subject: string }
  | { readonly target: string }
  | { readonly kind: string }
  | { readonly late: true }
  | { readonly destination: string }
  | { readonly named: MutationKey }
  | { readonly under: MutationKey };

export const EVERY_WRITE: WritePick = { every: true };

type GroupPick = Exclude<WritePick, { readonly every: true }>;

function groupOf(pick: GroupPick): string {
  if ("id" in pick) return `id:${pick.id}`;
  if ("key" in pick) return `key:${pick.key}`;
  if ("pressedKey" in pick) return `pressed:${pick.pressedKey}`;
  if ("subject" in pick) return `subject:${pick.subject}`;
  if ("target" in pick) return `target:${pick.target}`;
  if ("kind" in pick) return `kind:${pick.kind}`;
  if ("late" in pick) return "late";
  if ("destination" in pick) return `destination:${pick.destination}`;
  if ("named" in pick) return `named:${hashKey(pick.named)}`;
  return `under:${hashKey(pick.under)}`;
}

function picksOf(write: Write): GroupPick[] {
  const picks: GroupPick[] = [
    { id: write.id },
    { key: write.key },
    { pressedKey: write.pressedKey },
    { kind: write.kind },
  ];
  if (write.subject !== undefined) picks.push({ subject: write.subject });
  if (write.target !== undefined) picks.push({ target: write.target });
  if (write.status === "late") picks.push({ late: true });
  const kind = kindNamed(write.kind);
  const destination = kind?.destination?.(write.detail);
  if (destination !== undefined) picks.push({ destination });
  const name = kind?.named?.(write.detail);
  if (name !== undefined) {
    picks.push({ named: name });
    for (let length = 0; length <= name.length; length += 1) {
      picks.push({ under: name.slice(0, length) });
    }
  }
  return picks;
}

interface Group {
  readonly writes: Map<number, Write>;
  rows: readonly Write[] | undefined;
  readonly readers: Set<() => void>;
}

function inPressOrder(writes: Iterable<Write>): readonly Write[] {
  const rows = [...writes].sort((a, b) => a.id - b.id);
  return rows.length === 0 ? NO_WRITES : rows;
}

export function together(groups: readonly (readonly Write[])[]): readonly Write[] {
  if (groups.length === 0) return NO_WRITES;
  if (groups.length === 1) return groups[0] ?? NO_WRITES;
  const byId = new Map<number, Write>();
  for (const group of groups) for (const write of group) byId.set(write.id, write);
  return inPressOrder(byId.values());
}

export class WriteGroups {
  readonly #told = new Map<number, { readonly write: Write; readonly groups: readonly string[] }>();
  #rows: readonly Write[] | undefined = NO_WRITES;
  readonly #listeners = new Set<() => void>();
  readonly #groups = new Map<string, Group>();

  rows(): readonly Write[] {
    return this.#everyWrite();
  }

  picked(pick: WritePick): readonly Write[] {
    if ("every" in pick) return this.#everyWrite();
    const group = this.#groups.get(groupOf(pick));
    if (group === undefined) return NO_WRITES;
    group.rows ??= inPressOrder(group.writes.values());
    return group.rows;
  }

  subscribe(listener: () => void, picks: readonly WritePick[] = [EVERY_WRITE]): () => void {
    const groups = picks.map((pick) => ("every" in pick ? undefined : groupOf(pick)));
    for (const name of groups) {
      if (name === undefined) this.#listeners.add(listener);
      else this.#group(name).readers.add(listener);
    }
    return () => {
      for (const name of groups) {
        if (name === undefined) {
          this.#listeners.delete(listener);
          continue;
        }
        const group = this.#groups.get(name);
        if (group === undefined) continue;
        group.readers.delete(listener);
        this.#dropIfEmpty(name, group);
      }
    };
  }

  publish(changes: readonly (readonly [id: number, write: Write | undefined])[]): void {
    const touched = new Set<Group>();
    for (const [id, write] of changes) {
      const before = this.#told.get(id);
      if (before?.write === write) continue;
      const groups = write === undefined ? [] : picksOf(write).map(groupOf);
      for (const name of before?.groups ?? []) {
        const group = this.#groups.get(name);
        if (group === undefined || groups.includes(name)) continue;
        group.writes.delete(id);
        group.rows = undefined;
        touched.add(group);
        this.#dropIfEmpty(name, group);
      }
      if (write === undefined) {
        this.#told.delete(id);
        continue;
      }
      for (const name of groups) {
        const group = this.#group(name);
        group.writes.set(id, write);
        group.rows = undefined;
        touched.add(group);
      }
      this.#told.set(id, { groups, write });
    }
    this.#rows = undefined;
    const heard = new Set<() => void>();
    const tell = (readers: ReadonlySet<() => void>) => {
      for (const reader of readers) {
        if (heard.has(reader)) continue;
        heard.add(reader);
        reader();
      }
    };
    tell(this.#listeners);
    for (const group of touched) tell(group.readers);
  }

  #everyWrite(): readonly Write[] {
    this.#rows ??= inPressOrder([...this.#told.values()].map(({ write }) => write));
    return this.#rows;
  }

  #group(name: string): Group {
    let group = this.#groups.get(name);
    if (group === undefined) {
      group = { readers: new Set(), rows: NO_WRITES, writes: new Map() };
      this.#groups.set(name, group);
    }
    return group;
  }

  #dropIfEmpty(name: string, group: Group): void {
    if (group.writes.size === 0 && group.readers.size === 0 && this.#groups.get(name) === group) {
      this.#groups.delete(name);
    }
  }
}
