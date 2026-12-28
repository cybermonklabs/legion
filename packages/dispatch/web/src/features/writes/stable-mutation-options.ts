import {
  type DefaultError,
  hashKey,
  type MutationKey,
  replaceEqualDeep,
  type UseMutationOptions,
} from "@tanstack/react-query";
import { useInsertionEffect, useRef } from "react";

type Callback = (...args: unknown[]) => unknown;

type Options = Readonly<Record<string, unknown>>;

interface Kept {
  readonly newest: Map<string, Callback>;
  readonly trampolines: Map<string, Callback>;
  options: Options | undefined;
}

export function useStableMutationOptions<
  TData = unknown,
  TError = DefaultError,
  TVariables = void,
  TOnMutateResult = unknown,
>(
  options: UseMutationOptions<TData, TError, TVariables, TOnMutateResult>
): UseMutationOptions<TData, TError, TVariables, TOnMutateResult> {
  const ref = useRef<Kept | null>(null);
  const committed = ref.current;
  const previousKey = committed?.options?.mutationKey as MutationKey | undefined;
  const key = options.mutationKey;
  const detached =
    previousKey !== undefined &&
    key !== undefined &&
    previousKey !== key &&
    hashKey(previousKey) !== hashKey(key);
  const kept: Kept =
    committed === null || detached
      ? {
          newest: new Map(
            Object.entries(options).filter(([, value]) => typeof value === "function") as [
              string,
              Callback,
            ][]
          ),
          options: undefined,
          trampolines: new Map(),
        }
      : committed;
  const given = options as unknown as Options;
  const previous = kept.options;
  const stable =
    previous !== undefined && sameMeaning(kept, previous, given)
      ? previous
      : settled(kept, previous, given);
  useInsertionEffect(() => {
    for (const key of Object.keys(given)) {
      const value = given[key];
      if (typeof value === "function") kept.newest.set(key, value as Callback);
    }
    kept.options = stable;
    ref.current = kept;
  });
  return stable as unknown as typeof options;
}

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

function settled(kept: Kept, previous: Options | undefined, given: Options): Options {
  const options: Record<string, unknown> = {};
  for (const key of Object.keys(given)) {
    const before =
      previous !== undefined && Object.hasOwn(previous, key) ? previous[key] : undefined;
    options[key] = settledValue(kept, key, before, given[key]);
  }
  return options;
}

function settledValue(kept: Kept, key: string, before: unknown, value: unknown): unknown {
  if (typeof value === "function") return trampolineOf(kept, key);
  if (key === "mutationKey") return value === undefined ? value : (before ?? value);
  return replaceEqualDeep(before, value);
}

function trampolineOf(kept: Kept, key: string): Callback {
  let trampoline = kept.trampolines.get(key);
  if (trampoline === undefined) {
    trampoline = (...args) => (kept.newest.get(key) as Callback)(...args);
    kept.trampolines.set(key, trampoline);
  }
  return trampoline;
}
