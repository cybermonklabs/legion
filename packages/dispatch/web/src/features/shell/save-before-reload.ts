import {
  anyUnsavedInput,
  saveEverySessionBeforeUnload,
} from "@legion/proof-editor/editing-session";
import { useState } from "react";

export const SAVE_BOUND_MS = 5_000;

function afterSave<T>(then: () => T, beforeReload?: Promise<void>): Promise<T> {
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined && beforeReload === undefined) return Promise.resolve(then());
  const bound = Promise.withResolvers<void>();
  const timer = window.setTimeout(bound.resolve, SAVE_BOUND_MS);
  return Promise.race([Promise.all([saving, beforeReload]), bound.promise])
    .finally(() => window.clearTimeout(timer))
    .then(then);
}

export function reloadAfterSave(
  stillNeeded: () => boolean = () => true,
  beforeReload?: Promise<void>
): Promise<void> {
  return afterSave(() => {
    if (!stillNeeded()) return;
    window.location.reload();
  }, beforeReload);
}

export function reloadUnlessUnsaved(): Promise<boolean> {
  return afterSave(() => {
    if (anyUnsavedInput()) return false;
    window.location.reload();
    return true;
  });
}

export const UNSAVED_HOLD_WORDS =
  "Some edits are not saved in this browser - copy them, then Reload";

export function usePersonReload(): { held: boolean; press: () => void } {
  const [held, setHeld] = useState(false);
  return {
    held,
    press: () => {
      if (held) {
        void reloadAfterSave();
        return;
      }
      void reloadUnlessUnsaved().then((reloaded) => {
        if (!reloaded) setHeld(true);
      });
    },
  };
}
