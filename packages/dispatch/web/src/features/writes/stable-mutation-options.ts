import {
  type DefaultError,
  hashKey,
  type MutationKey,
  replaceEqualDeep,
  type UseMutationOptions,
} from "@tanstack/react-query";
import { useInsertionEffect, useState } from "react";

type Callback = (...args: unknown[]) => unknown;

type Options = Readonly<Record<string, unknown>>;

interface Kept {
  readonly newest: Map<string, Callback>;
  readonly trampolines: ReadonlyMap<string, Callback>;
  readonly options: Options | undefined;
}

export function useStableMutationOptions<
  TData = unknown,
  TError = DefaultError,
  TVariables = void,
  TOnMutateResult = unknown,
>(
  options: UseMutationOptions<TData, TError, TVariables, TOnMutateResult>
): UseMutationOptions<TData, TError, TVariables, TOnMutateResult> {
  const given = options as unknown as Options;
  const [committed, setCommitted] = useState(() => keptFor(fresh(given), given));
  const previousKey = committed.options?.mutationKey as MutationKey | undefined;
  const key = options.mutationKey;
  const detached =
    previousKey !== undefined &&
    key !== undefined &&
    previousKey !== key &&
    hashKey(previousKey) !== hashKey(key);
  const kept = keptFor(detached ? fresh(given) : committed, given);
  if (kept !== committed) setCommitted(kept);
  useInsertionEffect(() => {
    for (const key of Object.keys(given)) {
      const value = given[key];
      if (typeof value === "function") kept.newest.set(key, value as Callback);
    }
  });
  return kept.options as unknown as typeof options;
}

function fresh(options: Options): Kept {
  return {
    newest: new Map(
      Object.entries(options).filter(([, value]) => typeof value === "function") as [
        string,
        Callback,
      ][]
    ),
    options: undefined,
    trampolines: new Map(),
  };
}

function keptFor(kept: Kept, given: Options): Kept {
  const previous = kept.options;
  if (previous !== undefined && sameMeaning(kept, previous, given)) return kept;
  const trampolines = new Map(kept.trampolines);
  const options: Record<string, unknown> = {};
  for (const key of Object.keys(given)) {
    const before =
      previous !== undefined && Object.hasOwn(previous, key) ? previous[key] : undefined;
    const value = given[key];
    options[key] =
      typeof value === "function"
        ? trampolineOf(kept.newest, trampolines, key)
        : settledValue(key, before, value);
  }
  return { newest: kept.newest, options, trampolines };
}

function sameMeaning(kept: Kept, previous: Options, given: Options): boolean {
  const keys = Object.keys(given);
  return (
    keys.length === Object.keys(previous).length &&
    keys.every((key) => {
      if (!Object.hasOwn(previous, key)) return false;
      const value = given[key];
      if (typeof value !== "function")
        return settledValue(key, previous[key], value) === previous[key];
      const trampoline = kept.trampolines.get(key);
      return trampoline !== undefined && trampoline === previous[key];
    })
  );
}

function settledValue(key: string, before: unknown, value: unknown): unknown {
  if (key === "mutationKey") return value === undefined ? value : (before ?? value);
  return replaceEqualDeep(before, value);
}

function trampolineOf(
  newest: ReadonlyMap<string, Callback>,
  trampolines: Map<string, Callback>,
  key: string
): Callback {
  let trampoline = trampolines.get(key);
  if (trampoline === undefined) {
    trampoline = (...args) => (newest.get(key) as Callback)(...args);
    trampolines.set(key, trampoline);
  }
  return trampoline;
}
