import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import type { DesignConfig } from "@legion/design/config";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import type { RefObject } from "react";
import { REQUEST_DEADLINE_MS } from "./api/client";
import { useNamedScrollers } from "./components/scroll-box-names";
import { refPreviewCardContains, refPreviewOpenedIn } from "./features/refs/ref-preview-card";
import { selectionBarKeys } from "./features/threads/quote-reply";
import { SEND_DEADLINE_MS } from "./features/writes/keyed-write";

/** Names `TableShell`'s own box, alone and while `enabled`, by Dispatch's scroller rule. */
function useNamedTableBox(box: RefObject<HTMLElement | null>, enabled: boolean): void {
  useNamedScrollers(box, { enabled, selfOnly: true });
}

/** What Dispatch hands `configureDesign`: its write and read deadlines, the search box's bound,
 *  its reference preview's predicates, its selected words' bar keys, its document folds and its
 *  naming of a box that scrolls. `main.tsx` installs it in the app and `__tests__/setup.ts` in
 *  each unit test's realm, so the tests run the shared controls on the app's own values. */
export const DISPATCH_DESIGN_CONFIG: DesignConfig = {
  actionBounds: { sendMs: SEND_DEADLINE_MS, requestMs: REQUEST_DEADLINE_MS },
  searchMaxLength: SEARCH_QUERY_MAX,
  hoverCard: { contains: refPreviewCardContains, openedIn: refPreviewOpenedIn },
  selectionKeys: selectionBarKeys,
  folds: { anchor: foldAnchor, hiddenAttribute: OUTLINE_HIDDEN_ATTR },
  useNamedScrollers: useNamedTableBox,
};
