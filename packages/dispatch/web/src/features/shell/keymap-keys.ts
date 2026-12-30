import {
  catalogueEntry,
  isKeymapAction,
  type KeymapActionId,
  keepsOwnKeys,
  NO_PERSON_KEYS,
  type PersonKeys,
  SETTINGS_ACTIONS,
} from "./keymap-catalogue";
import { refusalOf } from "./keymap-refusal";

const CHANGEABLE: ReadonlySet<string> = new Set(
  SETTINGS_ACTIONS.filter((action) => !keepsOwnKeys(catalogueEntry(action)))
);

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
      CHANGEABLE.has(action) &&
      Array.isArray(keys) &&
      keys.every((key) => typeof key === "string")
    ) {
      named[action] = keys;
    }
  }
  let current = named;
  for (;;) {
    const kept: typeof named = {};
    let rejected = false;
    for (const [action, keys] of Object.entries(current) as [KeymapActionId, readonly string[]][]) {
      const accepted: string[] = [];
      for (const key of keys) {
        if (refusalOf(action, [...accepted, key], current).kind === "accepted") accepted.push(key);
      }
      rejected ||= accepted.length !== keys.length;
      if (keys.length === 0 || accepted.length > 0) kept[action] = accepted;
    }
    // Removing an override restores its default, which can conflict with a key that just passed.
    if (!rejected) return kept;
    current = kept;
  }
}

export function changedActionKeys(
  current: PersonKeys,
  action: KeymapActionId,
  keys: readonly string[] | undefined
): PersonKeys {
  const { [action]: _replaced, ...others } = current;
  const defaults = catalogueEntry(action).keys;
  const isDefault =
    keys === undefined ||
    (keys.length === defaults.length && keys.every((key, index) => key === defaults[index]));
  return isDefault ? others : { ...others, [action]: [...keys] };
}
