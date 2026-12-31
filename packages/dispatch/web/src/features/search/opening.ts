import type { PageAddress } from "../../lib/page-address";
import { appKeymap, type KeymapAction } from "../shell/keymap";
import { readSelectedIssues, scopeAtCursor } from "./bar-scope";

export interface Opening {
  readonly actions: KeymapAction[];
  readonly address: PageAddress;
  readonly block: ReturnType<typeof scopeAtCursor>;
  readonly selectedIssues: readonly string[];
}

export function readOpening(address: PageAddress): Opening {
  return {
    actions: appKeymap.actions(),
    address,
    block: scopeAtCursor(),
    selectedIssues: readSelectedIssues(),
  };
}
