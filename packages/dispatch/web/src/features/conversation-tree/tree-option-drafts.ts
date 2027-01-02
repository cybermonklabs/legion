import type { WriteRequest } from "../../api/client";

export interface OptionWords {
  readonly label: string;
  readonly description?: string;
  readonly id?: string;
  readonly key?: string;
}

export interface OptionDrop {
  readonly id: string;
  readonly revision?: string;
}

export interface OptionDraft {
  readonly options: readonly OptionWords[];
  readonly over: readonly OptionWords[];
  readonly revision?: string;
  readonly at: number;
  readonly failed?: string;
  readonly waitsFor?: string;
  readonly drops?: readonly OptionDrop[];
}

export interface OpenOption {
  readonly list: string;
  readonly at: number;
  readonly caret: number;
}

export interface OptionsShown {
  readonly drafts: ReadonlyMap<string, OptionDraft>;
  readonly open: OpenOption | null;
}

export interface OptionStore {
  readonly snapshot: () => OptionsShown;
  readonly subscribe: (listener: () => void) => () => void;
  readonly change: (
    list: string,
    change: (draft: OptionDraft | undefined) => OptionDraft | undefined
  ) => void;
  readonly rename: (from: string, to: string, change: (draft: OptionDraft) => OptionDraft) => void;
  readonly open: (open: OpenOption | null) => void;
}

function wordsOf(value: unknown): OptionWords | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const label: unknown = Reflect.get(value, "label");
  const description: unknown = Reflect.get(value, "description");
  const id: unknown = Reflect.get(value, "id");
  const key: unknown = Reflect.get(value, "key");
  if (typeof label !== "string") return undefined;
  return {
    key: typeof key === "string" && key !== "" ? key : crypto.randomUUID(),
    label,
    ...(typeof description === "string" && description !== "" ? { description } : {}),
    ...(typeof id === "string" && id !== "" ? { id } : {}),
  };
}

function dropOf(value: unknown): OptionDrop | undefined {
  if (typeof value === "string") return { id: value };
  if (typeof value !== "object" || value === null) return undefined;
  const id: unknown = Reflect.get(value, "id");
  const revision: unknown = Reflect.get(value, "revision");
  if (typeof id !== "string") return undefined;
  return { id, ...(typeof revision === "string" ? { revision } : {}) };
}

function draftOf(value: unknown): OptionDraft | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const list = (name: string) => {
    const held: unknown = Reflect.get(value, name);
    return Array.isArray(held) ? held.flatMap((each) => wordsOf(each) ?? []) : undefined;
  };
  const options = list("options");
  const over = list("over");
  const at: unknown = Reflect.get(value, "at");
  if (options === undefined || over === undefined || typeof at !== "number") return undefined;
  const text = (name: string) => {
    const held: unknown = Reflect.get(value, name);
    return typeof held === "string" ? { [name]: held } : {};
  };
  const dropped: unknown = Reflect.get(value, "drops");
  const drops = Array.isArray(dropped) ? dropped.flatMap((each) => dropOf(each) ?? []) : undefined;
  return {
    at,
    options,
    over,
    ...text("revision"),
    ...text("failed"),
    ...text("waitsFor"),
    ...(drops === undefined || drops.length === 0 ? {} : { drops }),
  };
}

function readDrafts(entry: string): ReadonlyMap<string, OptionDraft> {
  try {
    const held: unknown = JSON.parse(window.localStorage.getItem(entry) ?? "[]");
    if (!Array.isArray(held)) return new Map();
    return new Map(
      held.flatMap((pair: unknown) => {
        if (!Array.isArray(pair) || typeof pair[0] !== "string") return [];
        const draft = draftOf(pair[1]);
        return draft === undefined ? [] : [[pair[0], draft] as const];
      })
    );
  } catch {
    return new Map();
  }
}

function keepDrafts(entry: string, drafts: ReadonlyMap<string, OptionDraft>): void {
  try {
    if (drafts.size === 0) window.localStorage.removeItem(entry);
    else window.localStorage.setItem(entry, JSON.stringify([...drafts]));
  } catch {}
}

export function optionStore(entry: string): OptionStore {
  let shown: OptionsShown = { drafts: readDrafts(entry), open: null };
  const listeners = new Set<() => void>();
  const show = (next: OptionsShown) => {
    const kept = next.drafts !== shown.drafts;
    shown = next;
    if (kept) keepDrafts(entry, next.drafts);
    for (const listener of listeners) listener();
  };
  return {
    change: (list, change) => {
      const before = shown.drafts.get(list);
      const after = change(before);
      if (after === before) return;
      const drafts = new Map(shown.drafts);
      if (after === undefined) drafts.delete(list);
      else drafts.set(list, after);
      show({ ...shown, drafts });
    },
    open: (open) => {
      const before = shown.open;
      const same =
        before === open ||
        (before !== null &&
          open !== null &&
          before.list === open.list &&
          before.at === open.at &&
          before.caret === open.caret);
      if (!same) show({ ...shown, open });
    },
    rename: (from, to, change) => {
      const draft = shown.drafts.get(from);
      if (draft === undefined) return;
      const drafts = new Map(shown.drafts);
      drafts.delete(from);
      drafts.set(to, change(draft));
      const open = shown.open?.list === from ? { ...shown.open, list: to } : shown.open;
      show({ drafts, open });
    },
    snapshot: () => shown,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

export function sentOptions(options: readonly OptionWords[]): readonly OptionWords[] {
  return options.flatMap(({ key: _key, ...option }) => {
    const label = option.label.trim();
    return label === "" ? [] : [{ ...option, label }];
  });
}

export function sameOptions(one: readonly OptionWords[], other: readonly OptionWords[]): boolean {
  return (
    one.length === other.length &&
    one.every((option, at) => {
      const that = other[at];
      return (
        that !== undefined &&
        option.label.trim() === that.label.trim() &&
        (option.description ?? "") === (that.description ?? "") &&
        (option.id ?? "") === (that.id ?? "")
      );
    })
  );
}

export function rewordOptionsRequest(
  ask: string,
  options: readonly OptionWords[],
  revision: string | undefined
): WriteRequest {
  return {
    body: { options, ...(revision === undefined ? {} : { words_revision: revision }) },
    method: "PATCH",
    path: `/api/v2/asks/${encodeURIComponent(ask)}`,
  };
}
