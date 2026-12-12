import { QueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { createPortal } from "react-dom";

import { Margin } from "../margin/Margin";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { useDrawerPage } from "./drawer-page";
import { MarginSlotProvider, useFillMarginSlot, useMarginDrawerState } from "./margin-slot";
import { briefIssue } from "./view-reads-fixtures";

// What `details-drawer-focus.test.tsx` and `details-focus-keeper.test.tsx` both draw the new
// issue page's Details with, so a change to the drawer's shape (`MarginDrawer`,
// `MarginDrawerPage`) is made here once.

/** What the margin reads of the margin fixture's issue, answered before it asks: in Details the
 *  margin reads the page's brief issue read, held beside the whole. */
export function detailsDrawerClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", issue.key, "brief"], briefIssue(issue));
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
 *  `MarginDrawerPage`; `children`, what the case draws on the page; and the margin itself.
 *  A case can draw the margin later, as the shell's lazy `MarginColumn` can. */
export function DetailsDrawerShell({
  children,
  marginDrawn = true,
}: {
  children: ReactNode;
  marginDrawn?: boolean;
}): ReactNode {
  const drawer = useMarginDrawerState(issue.key);
  return (
    <MarginProvider>
      <MarginSlotProvider drawer={drawer} drawsSlot>
        <NewPageDrawerPage />
        {children}
        {marginDrawn ? <Margin /> : null}
      </MarginSlotProvider>
    </MarginProvider>
  );
}

/** Draws a case's pane through the actual drawer host, retaining its React context as the
 *  production Details slot does. The host detaches the pane when it leaves. */
export function DetailsDrawerPane({ children }: { children: ReactNode }): ReactNode {
  const [stage] = useState(() => document.createElement("div"));
  const attach = useCallback(
    (host: HTMLDivElement | null) => {
      if (host === null) return;
      host.append(stage);
      return () => {
        if (stage.parentElement === host) stage.remove();
      };
    },
    [stage]
  );
  const fill = useCallback(() => <div ref={attach} />, [attach]);
  useFillMarginSlot(fill);
  return createPortal(children, stage);
}
