/**
 * A module-level zod schema, or a module-level value made of zod schemas (a map of fields, a list),
 * built on its first use rather than when its module loads.
 *
 * A zod 4 (classic) schema instance carries some forty-five method closures of its own, and the
 * modules both Oh My Pi plugins bundle define hundreds of schemas at module scope, most of them for
 * answers and frames no session's start reads. `lazySchema` and `lazyList` defer building each
 * such value to its first use, and a value nothing uses is never built.
 *
 * The value `lazySchema` answers is a Proxy whose target is the schema's own slot (its name, its
 * builder and, once built, the schema), and whose every trap builds the schema once and forwards
 * to it, so the Proxy stands wherever the schema would. Its `parse` and `safeParse` are the built
 * schema's own closures; composing it (`z.object({ field: Proxy })`, `z.array(Proxy)`,
 * `z.optional(Proxy)`) stores the Proxy, and zod reads its internals at the first parse; a method
 * call on it (`.optional()`, `.extend()`, `.shape`) builds it; `instanceof` reads the built
 * schema's traits through it. A union, discriminated or not, reads its first option's internals
 * as it is made (zod 4.3.6's `$ZodUnion`), so it builds that option and no other. A module that
 * derives a schema from a lazy one at module scope defines the derived one lazily too, or the
 * derivation builds the base at load.
 *
 * A map of fields (`lazySchema("Fields", () => ({ id: z.string() }))`) stands as the plain object
 * it builds: `z.object(fields)` stores the Proxy as its shape and reads it at the first parse, and
 * a spread of it builds it. A list (`lazyList`) stands as the array it builds: its Proxy's target
 * is an array, so a check whether it is an array answers as the built list's (see `lazyList`).
 * Neither stands for a value whose methods read internal slots of their receiver, such as a `Map`,
 * a `Set` or a `Date`: such a method, called on the Proxy, throws.
 *
 * Three readings differ from the built schema's:
 *  - identity: the Proxy is not the schema it builds, so a `WeakSet`, `Map` or `===` that holds
 *    the one does not hold the other; mark the Proxy (`storesNothing(lazySchema(…))`), never the
 *    schema inside a builder;
 *  - zod's registries: `globalRegistry` keys a schema by identity, so a builder that registers
 *    what it answers (`.describe()`, `.meta()`, `.register()` last) would leave a Proxy whose
 *    metadata nothing finds, and the build refuses it, naming the schema;
 *  - `z.toJSONSchema` of a lazy root reads no registry metadata of the root itself.
 *
 * Each use carries a `@__PURE__` annotation before the call (`lazySchema("Name", () => …)`, and
 * `lazyList` alike), so a bundle that never names the value drops its definition. A builder that
 * reads its own value while it builds, directly or through other lazy values, throws, naming it.
 */
import { globalRegistry } from "zod";

/** A lazy value's Proxy target: what it builds, and the value once built. `lazySchema`'s target is
 *  a plain object with these fields, `lazyList`'s an array that carries them. */
interface Slot {
  readonly name: string;
  /** Unset once the schema is built, and while its build runs. */
  build: (() => object) | undefined;
  built: object | undefined;
}

/** The name of each lazy schema built so far, in the order the builds ran. */
const builtNames: string[] = [];

/** What the running `watchLazySchemaUses` records, while one runs. */
let watching: Set<string> | undefined;

function schemaOf(slot: Slot): object {
  watching?.add(slot.name);
  if (slot.built !== undefined) return slot.built;
  const build = slot.build;
  if (build === undefined) {
    throw new Error(
      `lazy schema ${slot.name} was read while it was being built: its builder reads it, directly or through another lazy schema's builder`
    );
  }
  slot.build = undefined;
  let built: object;
  try {
    built = build();
  } catch (error) {
    slot.build = build;
    throw error;
  }
  if (globalRegistry.has(built as Parameters<typeof globalRegistry.has>[0])) {
    slot.build = build;
    throw new Error(
      `lazy schema ${slot.name} answers a schema zod's globalRegistry holds (a builder ending in .describe(), .meta() or .register()): a lookup by the lazy schema would find no metadata, so define it eagerly or register nothing last`
    );
  }
  slot.built = built;
  builtNames.push(slot.name);
  return built;
}

// Every trap forwards to the built value, so nothing reads the target's own properties through the
// Proxy. The slot's fields are configurable, on an extensible target, so no Proxy invariant ties an
// answer to them. A list target also holds its own `length`, non-configurable and writable: the
// built list holds a `length` too, so the traps answer for it, and `getOwnPropertyDescriptor`
// reports it non-configurable, as a Proxy must report each property its target holds so.
const forwarding: ProxyHandler<Slot> = {
  get: (target, key) => Reflect.get(schemaOf(target), key),
  has: (target, key) => Reflect.has(schemaOf(target), key),
  ownKeys: (target) => Reflect.ownKeys(schemaOf(target)),
  // zod defines `_zod` and `_def` non-configurable, and a Proxy may report no property as
  // non-configurable that its own target lacks, so each one the target does not hold
  // non-configurable is reported configurable; a list's `length` is answered as the built list's.
  getOwnPropertyDescriptor: (target, key) => {
    const descriptor = Reflect.getOwnPropertyDescriptor(schemaOf(target), key);
    if (descriptor === undefined) return undefined;
    return Reflect.getOwnPropertyDescriptor(target, key)?.configurable === false
      ? descriptor
      : { ...descriptor, configurable: true };
  },
  getPrototypeOf: (target) => Reflect.getPrototypeOf(schemaOf(target)),
  set: (target, key, value) => Reflect.set(schemaOf(target), key, value),
  defineProperty: (target, key, descriptor) =>
    Reflect.defineProperty(schemaOf(target), key, descriptor),
  deleteProperty: (target, key) => Reflect.deleteProperty(schemaOf(target), key),
};

/**
 * The schema `build` answers, or the plain object it answers such as a map of fields, built on its
 * first use and once: `build` is dropped once it has run. `name` is the value's own (the constant
 * it is assigned to), for the errors above and for `lazySchemasBuilt`. A list goes through
 * `lazyList`: behind this Proxy's plain-object target it would not read as an array.
 */
export function lazySchema<T extends object>(name: string, build: () => T): T {
  const target: Slot = { name, build, built: undefined };
  return new Proxy(target, forwarding) as T;
}

/**
 * The list `build` answers, built on its first use and once, as `lazySchema` builds a schema. Its
 * Proxy's target is an array that carries the slot: where the language asks whether a value is an
 * array (`Array.isArray`, `JSON.stringify`, `concat`, `Object.prototype.toString`), it asks the
 * target, and every other reading forwards to the built list. `Array.isArray` reads the target
 * alone, so it builds nothing. Its `name` joins `lazySchemasBuilt`, a watch records its uses, and
 * the errors above name it, as they do a lazy schema.
 *
 * `build` answers an unfrozen array, and nothing freezes it later: a frozen list's `length` is not
 * writable, which a Proxy may not report while its target's own `length` is writable, so a read of
 * that descriptor (`Object.keys`, `Object.entries`, an object spread) would throw a TypeError.
 */
export function lazyList<T extends readonly unknown[]>(name: string, build: () => T): T {
  const target: Slot = Object.assign([], { name, build, built: undefined });
  return new Proxy(target, forwarding) as unknown as T;
}

/**
 * For tests: the name of each lazy schema this process has built, in the order it built them, so
 * a test can tell which schemas a path builds (the length is how many).
 */
export function lazySchemasBuilt(): readonly string[] {
  return builtNames.slice();
}

/**
 * For tests: records the name of each lazy schema a trap of its Proxy reaches, whether this
 * process has built it already or not, until the answered stop runs, which answers the names in
 * the order of their first use. Every build is a use, so a path that uses no lazy schema builds
 * none, also in a `bun test` process whose earlier files built the schemas the path would reach,
 * where `lazySchemasBuilt` alone would show no build.
 */
export function watchLazySchemaUses(): () => readonly string[] {
  const used = new Set<string>();
  watching = used;
  return () => {
    if (watching === used) watching = undefined;
    return [...used];
  };
}
