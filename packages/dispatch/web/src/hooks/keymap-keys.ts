import { isKeyText } from "./keymap";
import {
  catalogueEntry,
  isKeymapAction,
  type KeymapActionId,
  keepsOwnKeys,
  NO_PERSON_KEYS,
  type PersonKeys,
} from "./keymap-catalogue";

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

export function writePersonKeys(keys: PersonKeys): string {
  return JSON.stringify(keys);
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
