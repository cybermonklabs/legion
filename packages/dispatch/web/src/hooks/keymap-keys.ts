import { useCallback, useMemo } from "react";

import { isKeyText, type KeymapPerson, type KeysOf } from "./keymap";
import {
  catalogueEntry,
  isKeymapAction,
  type KeymapActionId,
  keepsOwnKeys,
  NO_PERSON_KEYS,
  type PersonKeys,
} from "./keymap-catalogue";
import type { KeyVerdict } from "./keymap-entry";
import { refusalOf } from "./keymap-refusal";
import { userPreferenceStorageKey, useUserPreference } from "./userPreference";

export function readPersonKeys(stored: string | null): PersonKeys {
  if (stored === null) return NO_PERSON_KEYS;
  let data: unknown;
  try {
    data = JSON.parse(stored);
  } catch {
    return NO_PERSON_KEYS;
  }
  if (data === null || typeof data !== "object" || Array.isArray(data)) return NO_PERSON_KEYS;
  const named: Partial<Record<KeymapActionId, readonly string[]>> = {};
  for (const [action, keys] of Object.entries(data)) {
    if (
      isKeymapAction(action) &&
      !keepsOwnKeys(catalogueEntry(action)) &&
      Array.isArray(keys) &&
      keys.every((key) => typeof key === "string" && isKeyText(key))
    ) {
      named[action] = [...new Set(keys)];
    }
  }
  return named;
}

function storedEntries(stored: string | null): Record<string, unknown> {
  if (stored === null) return {};
  try {
    const data: unknown = JSON.parse(stored);
    return data !== null && typeof data === "object" && !Array.isArray(data) ? { ...data } : {};
  } catch {
    return {};
  }
}

export function storedWithActionKeys(
  stored: string | null,
  action: KeymapActionId,
  keys: readonly string[] | undefined
): string {
  const { [action]: _replaced, ...others } = storedEntries(stored);
  const defaults = catalogueEntry(action).keys;
  const isDefault =
    keys === undefined ||
    (keys.length === defaults.length && keys.every((key, index) => key === defaults[index]));
  return JSON.stringify(isDefault ? others : { ...others, [action]: [...keys] });
}

const ADDS_NO_KEY: KeyVerdict = { kind: "accepted", notices: [] };

export function storedWithCheckedKeys(
  stored: string | null,
  action: KeymapActionId,
  keysOf: KeysOf
): { readonly stored: string | undefined; readonly verdict: KeyVerdict } {
  const kept = readPersonKeys(stored);
  const held = kept[action] ?? catalogueEntry(action).keys;
  const next = keysOf(held);
  const keys = next ?? catalogueEntry(action).keys;
  const verdict = keys.every((key) => held.includes(key))
    ? ADDS_NO_KEY
    : refusalOf(action, keys, kept);
  return {
    stored: verdict.kind === "accepted" ? storedWithActionKeys(stored, action, next) : undefined,
    verdict,
  };
}

const NO_STORED_KEYS = "{}";
const keptText = (stored: string | null) => stored;
const storedText = (text: string | null) => text ?? NO_STORED_KEYS;

export function usePersonKeys(login: string | undefined): KeymapPerson {
  const [stored, setStored] = useUserPreference("shell.keymap", keptText, storedText);
  const personKeys = useMemo(() => readPersonKeys(stored), [stored]);
  const change = useCallback(
    (action: KeymapActionId, keysOf: KeysOf) => {
      const now =
        login === undefined
          ? stored
          : window.localStorage.getItem(userPreferenceStorageKey(login, "shell.keymap"));
      const saved = storedWithCheckedKeys(now, action, keysOf);
      if (saved.stored !== undefined) setStored(saved.stored);
      return saved.verdict;
    },
    [login, setStored, stored]
  );
  const resetAll = useCallback(() => setStored(NO_STORED_KEYS), [setStored]);
  return useMemo(
    () => ({ change, login, personKeys, resetAll }),
    [change, login, personKeys, resetAll]
  );
}
