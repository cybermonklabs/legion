import {
  type DefaultError,
  hashKey,
  type MutationKey,
  replaceEqualDeep,
  type UseMutationOptions,
} from "@tanstack/react-query";
import { useInsertionEffect, useRef } from "react";

/** A function-valued option, as its trampoline calls it. */
type Callback = (...args: unknown[]) => unknown;

/** The options as the hook reads them, key by key. */
type Options = Readonly<Record<string, unknown>>;

/** What one holder of a write keeps of the options it hands `useMutation`. A render changes none
 *  of it but the trampolines it makes: the functions and the options are its last committed
 *  render's, so a render React throws away leaves the committed holder as it was. */
interface Kept {
  /** The newest committed render's function of each key that has held one, which that key's
   *  trampoline calls. A key that holds no function now keeps its last one: a run that still
   *  holds the trampoline calls it until `useMutation` hands that run the options without it. */
  readonly newest: Map<string, Callback>;
  /** The one trampoline of each key that has held a function, made by the first render that
   *  gives the key one. A trampoline holds nothing of the render that made it, so one made by a
   *  render React throws away is the trampoline the next render hands out. */
  readonly trampolines: Map<string, Callback>;
  /** The options the last committed render handed out; undefined before the first commit. */
  options: Options | undefined;
}

/**
 * The options a holder of a write builds on each render, made into options that keep their
 * identity across renders whose options mean the same. `useMutation` hands options of a new
 * identity to its observer (`MutationObserver.setOptions`), which tells every subscriber of the
 * mutation cache whenever any value differs by identity, and a holder writes its options inline:
 * a new object, new functions and a new `mutationKey` array on each render.
 *
 * Each function is a trampoline of its key, which keeps its identity and calls that key's
 * function of the newest committed render, so a run in flight, a retry and every later press
 * reach the newest committed callbacks and the values they close over. Every other value keeps
 * its identity while it holds the same values (`replaceEqualDeep`), and a `mutationKey` while it
 * hashes the same (`hashKey`, as TanStack tells keys apart). The object handed out is the last
 * committed one unless a value means something else, a key is added or taken away, or a key turns
 * from a function to anything else or back: a key TanStack reads by its presence, such as
 * `onMutate`, is then present exactly where the holder gave it, and a new key's hash, scope or
 * retry reaches the observer as before.
 *
 * A render's functions and options become the holder's only as React commits that render. A
 * render React throws away, such as a transition's that suspends, then leaves a press on the
 * committed holder running the committed render's functions, as `useMutation` itself does, which
 * hands its observer only a committed render's options.
 */
export function useStableMutationOptions<
  TData = unknown,
  TError = DefaultError,
  TVariables = void,
  TOnMutateResult = unknown,
>(
  options: UseMutationOptions<TData, TError, TVariables, TOnMutateResult>
): UseMutationOptions<TData, TError, TVariables, TOnMutateResult> {
  const ref = useRef<Kept | null>(null);
  ref.current ??= { newest: new Map(), options: undefined, trampolines: new Map() };
  const kept = ref.current;
  // TanStack's options are an interface, which TypeScript does not read as a record of its keys.
  const given = options as unknown as Options;
  const previous = kept.options;
  const stable =
    previous !== undefined && sameMeaning(kept, previous, given)
      ? previous
      : settled(kept, previous, given);
  // An insertion effect runs as React commits the render, before every layout effect of that
  // commit, a child's included, so an effect that presses the write runs this render's functions.
  // `useMutation` hands `stable` to its observer in a passive effect, after this one.
  useInsertionEffect(() => {
    for (const key of Object.keys(given)) {
      const value = given[key];
      if (typeof value === "function") kept.newest.set(key, value as Callback);
    }
    kept.options = stable;
  });
  return stable as unknown as typeof options;
}

/** Whether `given` means what `previous`, the options the last committed render handed out, mean:
 *  the same keys, each holding a function where it held one, and every other value the same
 *  (`settledValue`). */
function sameMeaning(kept: Kept, previous: Options, given: Options): boolean {
  const keys = Object.keys(given);
  return (
    keys.length === Object.keys(previous).length &&
    keys.every(
      (key) =>
        Object.hasOwn(previous, key) &&
        settledValue(kept, key, previous[key], given[key]) === previous[key]
    )
  );
}

/** The options handed out for `given`: each value as `settledValue` keeps it from `previous`. */
function settled(kept: Kept, previous: Options | undefined, given: Options): Options {
  const options: Record<string, unknown> = {};
  for (const key of Object.keys(given)) {
    const before =
      previous !== undefined && Object.hasOwn(previous, key) ? previous[key] : undefined;
    options[key] = settledValue(kept, key, before, given[key]);
  }
  return options;
}

/** What the options handed out hold under `key` where the holder gave `value` and the last
 *  committed options held `before`: the key's trampoline for a function, else `before` where it
 *  means the same as `value`, else `value`. */
function settledValue(kept: Kept, key: string, before: unknown, value: unknown): unknown {
  if (typeof value === "function") return trampolineOf(kept, key);
  if (key === "mutationKey") {
    return before !== undefined &&
      value !== undefined &&
      hashKey(before as MutationKey) === hashKey(value as MutationKey)
      ? before
      : value;
  }
  return replaceEqualDeep(before, value);
}

/** The trampoline of `key`, made the first time the key holds a function. */
function trampolineOf(kept: Kept, key: string): Callback {
  let trampoline = kept.trampolines.get(key);
  if (trampoline === undefined) {
    trampoline = (...args) => (kept.newest.get(key) as Callback)(...args);
    kept.trampolines.set(key, trampoline);
  }
  return trampoline;
}
