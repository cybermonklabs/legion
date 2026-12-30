export const WITHHELD = "<withheld>";

export const SCRUB_RUN = 10;

const SHORTEST_HELD = SCRUB_RUN;

export const HELD_PAST_LAPSE_MS = 60 * 60_000;

interface Held {
  readonly values: Set<string>;
  readonly windows: Set<string>;
  readonly forgets: Map<string, number>;
  publicPrefixes?: Map<string, number>;
}

const KEY = Symbol.for("@legion/contracts/held-secrets");

function held(): Held {
  const global = globalThis as { [KEY]?: Held };
  global[KEY] ??= { values: new Set(), windows: new Set(), forgets: new Map() };
  return global[KEY];
}

function addWindows(windows: Set<string>, value: string): void {
  for (let at = 0; at + SCRUB_RUN <= value.length; at += 1) {
    windows.add(value.slice(at, at + SCRUB_RUN));
  }
}

export function heldSecretFragment(value: string): string {
  return value.slice(held().publicPrefixes?.get(value) ?? 0);
}

function rebuildWindows(registry: Held): void {
  registry.windows.clear();
  for (const value of registry.values) addWindows(registry.windows, heldSecretFragment(value));
}

function forgetLapsed(registry: Held, now: number): void {
  let forgot = false;
  for (const [value, at] of registry.forgets) {
    if (at > now) continue;
    registry.forgets.delete(value);
    registry.values.delete(value);
    registry.publicPrefixes?.delete(value);
    forgot = true;
  }
  if (forgot) rebuildWindows(registry);
}

export function holdSecret(value: string, lapsesAt?: Date | number, publicPrefix = ""): string {
  if (value.length < SHORTEST_HELD) return value;
  const registry = held();
  forgetLapsed(registry, Date.now());
  const forgetAt = lapsesAt === undefined ? undefined : Number(lapsesAt) + HELD_PAST_LAPSE_MS;
  if (publicPrefix !== "" && value.length > publicPrefix.length && value.startsWith(publicPrefix)) {
    registry.publicPrefixes ??= new Map();
    const prefixes = registry.publicPrefixes;
    if (prefixes.get(value) !== publicPrefix.length) {
      prefixes.set(value, publicPrefix.length);
      if (registry.values.has(value)) rebuildWindows(registry);
    }
  }
  if (registry.values.has(value)) {
    const was = registry.forgets.get(value);
    if (was === undefined) return value;
    if (forgetAt === undefined) registry.forgets.delete(value);
    else if (forgetAt > was) registry.forgets.set(value, forgetAt);
    return value;
  }
  registry.values.add(value);
  if (forgetAt !== undefined) registry.forgets.set(value, forgetAt);
  addWindows(registry.windows, heldSecretFragment(value));
  return value;
}

function decoded(text: string): string {
  try {
    return decodeURIComponent(text);
  } catch {
    return text;
  }
}

export function holdUrlUserinfo(url: string): string {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return url;
  }
  if (parsed.username === "" && parsed.password === "") return url;
  const user = decoded(parsed.username);
  const password = decoded(parsed.password);
  for (const value of [parsed.username, parsed.password, user, password]) holdSecret(value);
  const pair = `${user}:${password}`;
  holdSecret(pair);
  holdSecret(btoa(String.fromCharCode(...new TextEncoder().encode(pair))));
  return url;
}

export function forgetHeldSecrets(): void {
  const registry = held();
  registry.values.clear();
  registry.windows.clear();
  registry.forgets.clear();
  registry.publicPrefixes?.clear();
}

export function scrub(text: string): string {
  const { windows, publicPrefixes } = held();
  if ((!windows.size && !publicPrefixes?.size) || text.length < SCRUB_RUN) return text;
  const spans: [number, number][] = [];
  for (let at = 0; at + SCRUB_RUN <= text.length; at += 1) {
    if (!windows.has(text.slice(at, at + SCRUB_RUN))) continue;
    const end = at + SCRUB_RUN;
    const last = spans.at(-1);
    if (last !== undefined && at <= last[1]) last[1] = end;
    else spans.push([at, end]);
  }
  for (const value of publicPrefixes?.keys() ?? []) {
    for (let at = text.indexOf(value); at !== -1; at = text.indexOf(value, at + 1)) {
      spans.push([at, at + value.length]);
    }
  }
  if (spans.length === 0) return text;
  if (publicPrefixes?.size) spans.sort(([left], [right]) => left - right);
  let out = "";
  let from = 0;
  for (const [start, end] of spans) {
    if (start > from || from === 0) {
      out += text.slice(from, start) + WITHHELD;
    }
    from = Math.max(from, end);
  }
  return out + text.slice(from);
}

const SCRUB_DEPTH = 8;

export function scrubError<T>(error: T, redact: (text: string) => string = scrub): T {
  scrubErrorIn(error, redact, new WeakSet(), 0);
  return error;
}

function scrubErrorIn(
  error: unknown,
  redact: (text: string) => string,
  seen: WeakSet<object>,
  depth: number
): void {
  if (!(error instanceof Error) || seen.has(error) || depth >= SCRUB_DEPTH) return;
  seen.add(error);
  const message = redact(error.message);
  if (message !== error.message) error.message = message;
  if (typeof error.stack === "string") {
    const stack = redact(error.stack);
    if (stack !== error.stack) error.stack = stack;
  }
  scrubFields(error, redact, seen, depth);
  scrubErrorIn(error.cause, redact, seen, depth + 1);
}

function scrubFields(
  value: object,
  redact: (text: string) => string,
  seen: WeakSet<object>,
  depth: number
): void {
  if (depth >= SCRUB_DEPTH) return;
  const isError = value instanceof Error;
  for (const key of Object.getOwnPropertyNames(value)) {
    if (isError && (key === "message" || key === "stack" || key === "cause")) continue;
    const descriptor = Object.getOwnPropertyDescriptor(value, key);
    if (descriptor === undefined || !("value" in descriptor)) continue;
    const field: unknown = descriptor.value;
    if (typeof field === "string") {
      const scrubbed = redact(field);
      if (
        scrubbed !== field &&
        (descriptor.writable === true || descriptor.configurable === true)
      ) {
        Object.defineProperty(value, key, { ...descriptor, value: scrubbed });
      }
    } else if (field instanceof Error) {
      scrubErrorIn(field, redact, seen, depth + 1);
    } else if (
      typeof field === "object" &&
      field !== null &&
      !seen.has(field) &&
      (Array.isArray(field) || Object.getPrototypeOf(field) === Object.prototype)
    ) {
      seen.add(field);
      scrubFields(field, redact, seen, depth + 1);
    }
  }
}

type Write = (chunk: unknown, ...rest: unknown[]) => boolean;

export function scrubProcessStreams(): void {
  for (const stream of [process.stdout, process.stderr]) {
    const marked = stream as typeof stream & { [KEY]?: true };
    if (marked[KEY]) continue;
    marked[KEY] = true;
    const write = stream.write.bind(stream) as Write;
    (stream as { write: Write }).write = (chunk: unknown, ...rest: unknown[]) => {
      if (typeof chunk === "string") return write(scrub(chunk), ...rest);
      if (chunk instanceof Uint8Array) {
        const text = new TextDecoder().decode(chunk);
        const scrubbed = scrub(text);
        return write(scrubbed === text ? chunk : scrubbed, ...rest);
      }
      return write(chunk, ...rest);
    };
  }
}
