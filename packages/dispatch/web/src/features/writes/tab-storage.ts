export function pageStorage(): Storage | undefined {
  try {
    return window.sessionStorage;
  } catch {
    return undefined;
  }
}

export type Shape<T> = (value: unknown) => value is T;

export type ShapeOf<S> = S extends Shape<infer T> ? T : never;

export const shape = {
  array:
    <T>(item: Shape<T>): Shape<T[]> =>
    (value): value is T[] =>
      Array.isArray(value) && value.every(item),
  boolean: ((value) => typeof value === "boolean") as Shape<boolean>,
  either:
    <S extends readonly Shape<unknown>[]>(...shapes: S): Shape<ShapeOf<S[number]>> =>
    (value): value is ShapeOf<S[number]> =>
      shapes.some((fits) => fits(value)),
  nullable:
    <T>(inner: Shape<T>): Shape<T | null> =>
    (value): value is T | null =>
      value === null || inner(value),
  number: ((value) => typeof value === "number" && Number.isFinite(value)) as Shape<number>,
  oneOf:
    <const V extends readonly (boolean | number | string | null)[]>(
      ...values: V
    ): Shape<V[number]> =>
    (value): value is V[number] =>
      values.includes(value as V[number]),
  optional:
    <T>(inner: Shape<T>): Shape<T | undefined> =>
    (value): value is T | undefined =>
      value === undefined || inner(value),
  record:
    <F extends Readonly<Record<string, Shape<unknown>>>>(
      fields: F
    ): Shape<{ readonly [K in keyof F]: ShapeOf<F[K]> }> =>
    (value): value is { readonly [K in keyof F]: ShapeOf<F[K]> } =>
      typeof value === "object" &&
      value !== null &&
      !Array.isArray(value) &&
      Object.entries(fields).every(([name, field]) => field(Reflect.get(value, name))),
  string: ((value) => typeof value === "string") as Shape<string>,
  unknown: ((_value) => true) as Shape<unknown>,
} as const;

export function entryNames(storage: Storage, prefix: string): string[] {
  return Array.from({ length: storage.length }, (_, index) => storage.key(index)).filter(
    (name): name is string => name?.startsWith(prefix) === true
  );
}

export function readEntry(storage: Storage, name: string): unknown {
  try {
    return JSON.parse(storage.getItem(name) ?? "null");
  } catch {
    return undefined;
  }
}

export function removeEntry(storage: Storage | undefined, name: string): void {
  try {
    storage?.removeItem(name);
  } catch {}
}

export function loginOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const login: unknown = Reflect.get(value, "login");
  return typeof login === "string" ? login : undefined;
}

export type EntryVerdict<T> =
  | { readonly verdict: "absent" }
  | { readonly verdict: "damaged" }
  | { readonly verdict: "another person's" }
  | { readonly verdict: "read"; readonly value: T }
  | { readonly verdict: "unreadable"; readonly value: unknown };

export function judgeEntry<T>(
  storage: Storage,
  name: string,
  readable: Shape<T>,
  login: string | undefined
): EntryVerdict<T> {
  let text: string | null;
  try {
    text = storage.getItem(name);
  } catch {
    return { verdict: "absent" };
  }
  if (text === null) return { verdict: "absent" };
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return { verdict: "damaged" };
  }
  const named = loginOf(value);
  if (login !== undefined && named !== undefined && named !== login) {
    return { verdict: "another person's" };
  }
  return readable(value) ? { value, verdict: "read" } : { value, verdict: "unreadable" };
}

export function dropsEntry(verdict: EntryVerdict<unknown>["verdict"]): boolean {
  return verdict === "damaged" || verdict === "another person's";
}
