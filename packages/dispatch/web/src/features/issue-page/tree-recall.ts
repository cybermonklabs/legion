/**
 * What one build of the issue's tree keeps for the next (`issue-tree.ts`'s `IssueTreeBuilder`),
 * so that after one read answers, the next build makes again only what that answer changed and
 * takes every other value as it was, the same object.
 *
 * Each value is kept beside the inputs it was made from, and made again only where one of them is
 * no longer the one it was made from (`sameInputs`): a value made from an object, such as the
 * draft of one item of a read, by that object (`Remembered`); the one value of its kind a build
 * makes (`RememberedLast`); and a value kept by text, such as the order of one parent's children
 * (`RememberedByText`). Each is given, when it is built, the one function that makes its values,
 * and hands that function the key and the inputs and nothing else, so the inputs a value is kept
 * by are every argument it was made from: none can be left out of the comparison and leave a kept
 * value standing over a changed one. One that keeps nothing makes every value anew, which is the
 * whole build (`buildIssueTree`).
 *
 * The module holds no React and reads no model of its own, so the context the tree's names are
 * read from (`target-naming.ts`) keeps its values by it too.
 */

/** One value as it was made, with the inputs it was made from. */
interface Made<A, V> {
  readonly inputs: A;
  readonly value: V;
}

/** Whether `one` and `other` hold one value at each place (`Object.is`). */
export function sameItems(one: readonly unknown[], other: readonly unknown[]): boolean {
  if (one.length !== other.length) return false;
  for (let at = 0; at < one.length; at += 1) {
    if (!Object.is(one[at], other[at])) return false;
  }
  return true;
}

/** Whether `one` and `other` hold one value at each of `fields` (`Object.is`). */
export function sameFields<T>(fields: readonly (keyof T)[], one: T, other: T): boolean {
  return fields.every((field) => Object.is(one[field], other[field]));
}

/** Whether two lists of inputs are the same: at each place one value, or two lists that hold one
 *  value at each place (`sameItems`), since a list such as a node's parents or its children is
 *  made anew on each build though what it holds has not changed. */
function sameInputs(kept: readonly unknown[], given: readonly unknown[]): boolean {
  if (kept.length !== given.length) return false;
  for (let at = 0; at < given.length; at += 1) {
    const one = kept[at];
    const other = given[at];
    if (Object.is(one, other)) continue;
    if (!Array.isArray(one) || !Array.isArray(other) || !sameItems(one, other)) return false;
  }
  return true;
}

/** Where values made from inputs are kept by their keys: by object (`WeakMap`) or by text
 *  (`Generations`). */
interface Store<K, M> {
  get(key: K): M | undefined;
  set(key: K, made: M): void;
}

/** The value of `key` and `inputs`: where `keeps`, the one `store` keeps for `key` where it was
 *  made from these inputs, else one made by `make` now and kept in its place; one made now
 *  every time where it does not keep. */
function keptOf<K, A extends unknown[], V>(
  keeps: boolean,
  store: Store<K, Made<A, V>>,
  make: (key: K, ...inputs: A) => V,
  key: K,
  inputs: A
): V {
  if (!keeps) return make(key, ...inputs);
  const made = store.get(key);
  if (made !== undefined && sameInputs(made.inputs, inputs)) return made.value;
  const value = make(key, ...inputs);
  store.set(key, { inputs, value });
  return value;
}

/** One value kept per key object, made by `make` from the key and the inputs beside it, and made
 *  again only where an input is no longer the one it was made from. The key holds the value no
 *  longer than the key itself lives (`WeakMap`). */
export class Remembered<K extends object, A extends unknown[], V> {
  readonly #keeps: boolean;
  readonly #make: (key: K, ...inputs: A) => V;
  readonly #made = new WeakMap<K, Made<A, V>>();

  constructor(keeps: boolean, make: (key: K, ...inputs: A) => V) {
    this.#keeps = keeps;
    this.#make = make;
  }

  /** The value of `key` and `inputs` (`keptOf`). */
  of(key: K, ...inputs: A): V {
    return keptOf(this.#keeps, this.#made, this.#make, key, inputs);
  }
}

/** The one value of its kind a build makes, kept while its inputs are the ones it was made
 *  from. */
export class RememberedLast<A extends unknown[], V> {
  readonly #keeps: boolean;
  readonly #make: (...inputs: A) => V;
  #made: Made<A, V> | undefined = undefined;
  readonly #store: Store<undefined, Made<A, V>> = {
    get: () => this.#made,
    set: (_, made) => {
      this.#made = made;
    },
  };
  readonly #makeValue = (_: undefined, ...inputs: A): V => this.#make(...inputs);

  constructor(keeps: boolean, make: (...inputs: A) => V) {
    this.#keeps = keeps;
    this.#make = make;
  }

  /** The value of `inputs` (`keptOf`), with no key for its one slot. */
  of(...inputs: A): V {
    return keptOf(this.#keeps, this.#store, this.#makeValue, undefined, inputs);
  }
}

/** Values kept by text for two builds: a key that neither the build now nor the one before it
 *  asked for or set is forgotten at the next build's `turn`, so what is kept is never more than
 *  two builds hold. */
export class Generations<V> {
  #now = new Map<string, V>();
  #before = new Map<string, V>();

  /** Begins a build. */
  turn(): void {
    this.#before = this.#now;
    this.#now = new Map();
  }

  get(key: string): V | undefined {
    const now = this.#now.get(key);
    if (now !== undefined) return now;
    const before = this.#before.get(key);
    if (before !== undefined) this.#now.set(key, before);
    return before;
  }

  set(key: string, value: V): void {
    this.#now.set(key, value);
  }
}

/** One value kept per text key for two builds (`Generations`), made by `make` from the key and
 *  the inputs beside it, as `Remembered` keeps one per object. */
export class RememberedByText<A extends unknown[], V> {
  readonly #keeps: boolean;
  readonly #make: (key: string, ...inputs: A) => V;
  readonly #made = new Generations<Made<A, V>>();

  constructor(keeps: boolean, make: (key: string, ...inputs: A) => V) {
    this.#keeps = keeps;
    this.#make = make;
  }

  /** Begins a build (`Generations.turn`). */
  turn(): void {
    this.#made.turn();
  }

  /** The value of `key` and `inputs` (`keptOf`). */
  of(key: string, ...inputs: A): V {
    return keptOf(this.#keeps, this.#made, this.#make, key, inputs);
  }
}
