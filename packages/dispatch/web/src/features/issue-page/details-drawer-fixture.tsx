import { QueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { Margin } from "../margin/Margin";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { useDrawerPage } from "./drawer-page";
import {
  type MarginRegistration,
  MarginSlotProvider,
  useMarginDrawerState,
  useRegisterMarginSlot,
} from "./margin-slot";
import { PAGE_WORDS } from "./NoTooltips";
import { PAGE_SURFACE_LOOKS } from "./page-looks";

/** Real page surface data for cases with a document and no properties panel. */
export const DETAILS_REGISTRATION: MarginRegistration = {
  documentUp: true,
  looks: PAGE_SURFACE_LOOKS,
  panelHost: () => {},
  words: PAGE_WORDS,
};

// What `details-drawer-focus.test.tsx` and `details-focus-keeper.test.tsx` both draw the new
// issue page's Details with, so a change to the drawer's shape (`MarginDrawer`,
// `MarginDrawerPage`) is made here once.

/** What the margin reads of the margin fixture's issue, answered before it asks. */
export function detailsDrawerClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  return queryClient;
}

/** Registers the new issue page's `MarginDrawerPage` on the shell's drawer (`useDrawerPage`). */
function NewPageDrawerPage(): null {
  useDrawerPage(issue);
  return null;
}

/** The shell as it draws the new issue page's frame (`app.tsx`'s `ShellProviders`): the margin's
 *  providers, with Details as the margin's drawer, closed on the load and holding the new page's
 *  `MarginDrawerPage`; `children`, what the case draws on the page; and the margin itself. */
export function DetailsDrawerShell({ children }: { children: ReactNode }): ReactNode {
  const drawer = useMarginDrawerState(issue.key);
  return (
    <MarginProvider>
      <MarginSlotProvider drawer={drawer} drawsSlot>
        <NewPageDrawerPage />
        {children}
        <Margin />
      </MarginSlotProvider>
    </MarginProvider>
  );
}

/** Draws a case's pane through the actual drawer host, retaining its React context as the
 *  production Details slot does. The host detaches the pane when it leaves. */
export function DetailsDrawerPane({ children }: { children: ReactNode }): ReactNode {
  const [stage] = useState(() => document.createElement("div"));
  const attachment = useRef<object | undefined>(undefined);
  const attach = useCallback(
    (host: HTMLElement) => {
      const entry = {};
      attachment.current = entry;
      host.append(stage);
      return () => {
        if (attachment.current !== entry) return;
        attachment.current = undefined;
        if (stage.parentElement === host) stage.remove();
      };
    },
    [stage]
  );
  const registration = useMemo(
    () => ({ ...DETAILS_REGISTRATION, documentUp: false, panelHost: attach }),
    [attach]
  );
  useRegisterMarginSlot(registration);
  return createPortal(children, stage);
}
