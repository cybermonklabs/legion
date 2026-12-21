import { hashKey, type MutationKey } from "@tanstack/react-query";

import type { Write } from "./write-store";

const NO_WRITES: readonly Write[] = Object.freeze([]);

/**
 * Which of the store's writes a reader reads (`Writes.picked`, `useWriteSelection`): every write;
 * the write of one id; the writes of one key (`Write.key`), of one key pressed under
 * (`Write.pressedKey`), of one subject, of one target's line or of one kind; every write past its
 * deadline (`late`); the writes their kind says go to one destination now
 * (`WriteKind.destination`); or the writes their kind names (`WriteKind.named`) by one name, or by
 * any name under one prefix. A prefix holds each name whose first elements hash as the prefix does
 * (`hashKey`), which is TanStack's prefix match (`partialMatchKey`) for a name of strings, as every
 * name is.
 */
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

/** Every write the store holds, as a reader picks them (`WritePick`). */
export const EVERY_WRITE: WritePick = { every: true };

/** A pick of some of the store's writes, each a group of them (`groupOf`): every pick but
 *  `EVERY_WRITE`. */
export type GroupPick = Exclude<WritePick, { readonly every: true }>;

/** The name of the group of writes `pick` picks: the one place a group is named, for a reader's
 *  pick and for each pick that picks a write (`WriteGroups`' `picksOf`) alike. */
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

/** One group of the store's writes (`groupOf`): each write in it as the store last told its
 *  readers of it, by id; the array a reader reads of them, made as it is first read after a
 *  change; and the readers told of each change of a write in it. */
interface Group {
  readonly writes: Map<number, Write>;
  rows: readonly Write[] | undefined;
  readonly readers: Set<() => void>;
}

/** `writes` in press order (`Write.id`), as the store's readers read them. */
function inPressOrder(writes: Iterable<Write>): readonly Write[] {
  const rows = [...writes].sort((a, b) => a.id - b.id);
  return rows.length === 0 ? NO_WRITES : rows;
}

/** The writes of `groups`, each group a pick's (`WriteGroups.picked`), in press order, each once. */
export function together(groups: readonly (readonly Write[])[]): readonly Write[] {
  if (groups.length === 0) return NO_WRITES;
  if (groups.length === 1) return groups[0] ?? NO_WRITES;
  const byId = new Map<number, Write>();
  for (const group of groups) for (const write of group) byId.set(write.id, write);
  return inPressOrder(byId.values());
}

/**
 * The store's writes as it last told its readers of them (`Writes`), in a group for each pick that
 * picks them (`picksOf`), with the readers of each group: a reader reads only the writes its picks
 * pick, and hears only of their changes.
 */
export class WriteGroups {
  /** The picks that pick a write, but `EVERY_WRITE`: one group for each. */
  readonly #picksOf: (write: Write) => readonly GroupPick[];
  /** Each write as the store last told its readers of it (`publish`), with the groups it sits in:
   *  what every reader reads, until the store tells them of its next change. */
  readonly #told = new Map<number, { readonly write: Write; readonly groups: readonly string[] }>();
  /** Every write as last told, in press order, made as it is first read after a change. */
  #rows: readonly Write[] | undefined = NO_WRITES;
  /** The readers of every write, each told of every change. */
  readonly #listeners = new Set<() => void>();
  /** The writes as last told by each group they sit in, with the group's readers: a group lives
   *  while it holds a write or has a reader. */
  readonly #groups = new Map<string, Group>();

  constructor(picksOf: (write: Write) => readonly GroupPick[]) {
    this.#picksOf = picksOf;
  }

  /** Every write as last told, in press order: one array until a write changes. */
  rows(): readonly Write[] {
    return this.#everyWrite();
  }

  /** The writes `pick` picks, in press order, as the store last told its readers of them: one
   *  array until one of them changes. Every write but those it picks is left unread: each write
   *  sits in a group for each pick that picks it. */
  picked(pick: WritePick): readonly Write[] {
    if ("every" in pick) return this.#everyWrite();
    const group = this.#groups.get(groupOf(pick));
    if (group === undefined) return NO_WRITES;
    group.rows ??= inPressOrder(group.writes.values());
    return group.rows;
  }

  /** Tells `listener` of each change of a write one of `picks` picks (`WritePick`), from now on: a
   *  write that changes, comes or goes, or moves into or out of the pick. A reader of every write
   *  (`EVERY_WRITE`, the default) is told of every change. */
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

  /** Tells the readers of each of `changes`, a write by id as it stands now, or `undefined` for
   *  one that went: each write takes its place in every group it sits in now (`picksOf`), and
   *  leaves each it sat in before and no longer does. Then every reader of every write is told,
   *  and each reader of a group a write left, joined or changed in, once however many such groups
   *  it reads: a reader of other writes hears nothing, and reads nothing. */
  publish(changes: readonly (readonly [id: number, write: Write | undefined])[]): void {
    const touched = new Set<Group>();
    for (const [id, write] of changes) {
      const before = this.#told.get(id);
      if (before?.write === write) continue;
      const groups = write === undefined ? [] : this.#picksOf(write).map(groupOf);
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

  /** Every write as last told, in press order (`rows`). */
  #everyWrite(): readonly Write[] {
    this.#rows ??= inPressOrder([...this.#told.values()].map(({ write }) => write));
    return this.#rows;
  }

  /** The group named `name`, made empty where there is none. */
  #group(name: string): Group {
    let group = this.#groups.get(name);
    if (group === undefined) {
      group = { readers: new Set(), rows: NO_WRITES, writes: new Map() };
      this.#groups.set(name, group);
    }
    return group;
  }

  /** Lets go of the group named `name` once it holds no write and has no reader. */
  #dropIfEmpty(name: string, group: Group): void {
    if (group.writes.size === 0 && group.readers.size === 0 && this.#groups.get(name) === group) {
      this.#groups.delete(name);
    }
  }
}
