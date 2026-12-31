import {
  anyUnsavedInput,
  saveEverySessionBeforeUnload,
} from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";
import { useState } from "react";

export const SAVE_BOUND_MS = 5_000;

function answeredWithinBound(saving: Promise<SaveOutcome[]>): Promise<SaveOutcome[] | undefined> {
  const bound = Promise.withResolvers<undefined>();
  const timer = window.setTimeout(() => bound.resolve(undefined), SAVE_BOUND_MS);
  return Promise.race([saving, bound.promise]).finally(() => window.clearTimeout(timer));
}

function afterSave<T>(then: () => T): Promise<T> {
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined) return Promise.resolve(then());
  return answeredWithinBound(saving).then(then);
}

export function reloadAfterSave(stillNeeded: () => boolean = () => true): Promise<void> {
  return afterSave(() => {
    if (!stillNeeded()) return;
    window.location.reload();
  });
}

export function reloadUnlessUnsaved(beforeReload: () => void = () => {}): Promise<boolean> {
  return afterSave(() => {
    if (anyUnsavedInput()) return false;
    beforeReload();
    window.location.reload();
    return true;
  });
}

export const UNSAVED_HOLD_WORDS =
  "Some edits are not saved in this browser - copy them, then Reload";

export function usePersonReload(beforeReload?: () => void): { held: boolean; press: () => void } {
  const [held, setHeld] = useState(false);
  return {
    held,
    press: () => {
      if (held) {
        void reloadAfterSave(() => {
          beforeReload?.();
          return true;
        });
        return;
      }
      void reloadUnlessUnsaved(beforeReload).then((reloaded) => {
        if (!reloaded) setHeld(true);
      });
    },
  };
}
