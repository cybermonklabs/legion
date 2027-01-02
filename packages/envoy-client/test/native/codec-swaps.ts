import { afterEach, expect, mock, test } from "bun:test";
import * as contracts from "@legion/contracts";
import * as native from "@legion/contracts/envoy-native";

export const REAL = { ...native };
const REAL_ENVELOPE = { ...contracts };
export const MUTANT = "a mutant's text";

export interface Swap {
  readonly form: string;
  readonly codec: string;
  readonly mutant: (...args: never[]) => unknown;
  readonly path: () => unknown;
  readonly shows: unknown;
}

export const writer = (form: string, codec: keyof typeof REAL, path: () => unknown): Swap => ({
  form,
  codec,
  mutant: () => MUTANT,
  path,
  shows: MUTANT,
});

export const reader = (
  form: string,
  codec: string,
  value: unknown,
  path: () => unknown,
  shows = value
): Swap => ({ form, codec, mutant: () => value, path, shows });

export function formsIn(files: Record<string, object>): string[] {
  return Object.entries(files).flatMap(([file, forms]) =>
    Object.entries(forms).flatMap(([name, rows]) =>
      typeof rows === "string" ? [] : [`${file} ${name}`]
    )
  );
}

function put(codec?: string, mutant?: Swap["mutant"]): void {
  const swapped = codec === undefined ? {} : { [codec]: mutant };
  const isEnvelope = codec === "decodeEnvelope";
  mock.module("@legion/contracts", () => ({ ...REAL_ENVELOPE, ...(isEnvelope && swapped) }));
  mock.module("@legion/contracts/envoy-native", () => ({ ...REAL, ...(!isEnvelope && swapped) }));
}

export function playSwaps(swaps: readonly Swap[]): void {
  afterEach(() => put());
  for (const [index, { form, codec, mutant, path, shows }] of swaps.entries()) {
    test(`${form}: a mutant of ${codec} shows in what the library does (${index + 1})`, async () => {
      expect(await path()).not.toEqual(shows);
      put(codec, mutant);
      expect(await path()).toEqual(shows);
    });
  }
}
