import { createContext, type KeyboardEvent } from "react";

import type { StoredNode } from "./tree-lines";
import type { OptionStore } from "./tree-option-drafts";

export interface OptionEdits {
  readonly store: OptionStore;
  readonly mayEdit: (list: string) => boolean;
  readonly press: (list: string, at: number) => void;
  readonly type: (list: string, at: number, text: string) => void;
  readonly keyDown: (list: string, at: number, event: KeyboardEvent<HTMLTextAreaElement>) => void;
  readonly blur: (list: string) => void;
  readonly takes: (line: string) => boolean;
  readonly make: (line: string, words?: string) => boolean;
  readonly into: (question: string) => boolean;
  readonly reaches: (question: string) => boolean;
  readonly made: (key: string, stored: StoredNode) => boolean;
  readonly sentWith: (line: string) => readonly string[] | undefined;
}

export const OptionEditsContext = createContext<OptionEdits | null>(null);
