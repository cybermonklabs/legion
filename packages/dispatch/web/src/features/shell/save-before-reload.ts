import {
  anyUnsavedInput,
  saveEverySessionBeforeUnload,
} from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";
import { useState } from "react";

import { keepHoldOverReload } from "./typing-hold";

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

function reloadThePage(): void {
  keepHoldOverReload();
  window.location.reload();
}

export function reloadAfterSave(stillNeeded: () => boolean = () => true): Promise<void> {
  return afterSave(() => {
    if (!stillNeeded()) return;
    reloadThePage();
  });
}

export function reloadForAnotherPerson(): Promise<void> {
  return afterSave(() => window.location.reload());
}

export function reloadUnlessUnsaved(): Promise<boolean> {
  return afterSave(() => {
    if (anyUnsavedInput()) return false;
    reloadThePage();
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
