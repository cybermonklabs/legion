import { QueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { Margin } from "../margin/Margin";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { useDrawerPage } from "./drawer-page";
import { useHistoryReads } from "./history-reads";
import { IssueHistory } from "./IssueHistory";
import {
  DETAILS_STAGES,
  DrawerSourceContext,
  type MarginDrawer,
  type MarginDrawerControls,
  MarginDrawerControlsContext,
  MarginSlotProvider,
  useFillMarginSlot,
  useMarginDrawerState,
} from "./margin-slot";

// What `details-drawer-focus.test.tsx` and `details-focus-keeper.test.tsx` both draw the new
// issue page's Details with, so a change to the drawer's shape (`MarginDrawer`,
// `MarginDrawerPage`) is made here once.

/** A standalone history's mounted read owner; the app supplies Details' prepared owner instead. */
export function StandaloneHistory(
  props: Omit<ComponentProps<typeof IssueHistory>, "reads">
): ReactNode {
  const reads = useHistoryReads(props.issue, props.visitMark);
  useLayoutEffect(() => {
    reads.setActive(true, props.open);
  }, [props.open, reads]);
  return <IssueHistory {...props} reads={reads} />;
}

/** The drawn history entries, newest first, excluding the unread divider. */
export function historyEntries(): HTMLElement[] {
  return [
    ...document.querySelectorAll<HTMLElement>("[data-history-day] > ol > [data-history-entry]"),
  ];
}

/** A controlled drawer for tests that supply each open, close and page from their own state.
 *  Production has only the shell-held drawer. Keep the controlled adapter here so those cases
 *  retain their setters, stable controls and whole-drawer stages without a shipped second path. */
export function TestMarginSlotProvider({
  children,
  drawer,
  ...props
}: ComponentProps<typeof MarginSlotProvider> & { drawer?: MarginDrawer }): ReactNode {
  return (
    <MarginSlotProvider {...props}>
      <TestDrawerSource drawer={drawer}>{children}</TestDrawerSource>
    </MarginSlotProvider>
  );
}

/** Keeps the margin mounted when its host changes, as the shell's providers do. */
function TestDrawerSource({
  children,
  drawer,
}: {
  children: ReactNode;
  drawer: MarginDrawer | undefined;
}): ReactNode {
  const inherited = useContext(DrawerSourceContext);
  const openNow = useRef(false);
  openNow.current = drawer?.open === true;
  const setOpen = drawer?.setOpen;
  const setPage = drawer?.setPage;
  const closedByReader = drawer?.closedByReader;
  const pageNow = useRef(drawer?.page);
  pageNow.current = drawer?.page;
  const controls = useMemo<MarginDrawerControls | undefined>(
    () =>
      setOpen === undefined || setPage === undefined || closedByReader === undefined
        ? undefined
        : {
            closedByReader,
            get page() {
              return pageNow.current;
            },
            isOpen: () => openNow.current,
            setOpen,
            setPage,
          },
    [closedByReader, setOpen, setPage]
  );
  const source = useMemo(
    () =>
      drawer === undefined || controls === undefined
        ? undefined
        : {
            controls,
            drawer: () => drawer,
            drawn: () => (drawer.open ? DETAILS_STAGES.length : -1),
            rowsDrawn: () => (drawer.open ? 0 : -1),
            rowsSettled: () => drawer.open,
            stageDrawn: () => drawer.open,
            subscribe: () => () => undefined,
            subscribeReads: () => () => undefined,
          },
    [controls, drawer]
  );
  return (
    <DrawerSourceContext.Provider value={drawer === undefined ? inherited : source}>
      <MarginDrawerControlsContext.Provider
        value={drawer === undefined ? inherited?.controls : controls}
      >
        {children}
      </MarginDrawerControlsContext.Provider>
    </DrawerSourceContext.Provider>
  );
}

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
      <TestMarginSlotProvider drawer={drawer} drawsSlot>
        <NewPageDrawerPage />
        {children}
        <Margin />
      </TestMarginSlotProvider>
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
