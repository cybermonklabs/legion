import { type ReactNode, Suspense, useCallback, useState } from "react";
import { useLocation } from "react-router-dom";

import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { useCloseOnNavigation } from "../../hooks/useDialog";
import { routeIsInbox } from "../refs/page-routes";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { LazyInboxDrawer, preloadInboxDrawer } from "./inbox-drawer-loader";

function InboxDrawerMount(): ReactNode {
  const [open, setOpen] = useShellMount("inbox-drawer");
  const [drawn, setDrawn] = useState(false);
  if (open && !drawn) setDrawn(true);
  const close = useCallback(() => setOpen(false), [setOpen]);
  useCloseOnNavigation(open, close);
  const { pathname } = useLocation();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "inbox-drawer",
      keys: "i",
      label: "Open the inbox",
      order: 100,
      run: () => {
        void preloadInboxDrawer();
        setOpen(!open);
      },
      when: () => !routeIsInbox(pathname),
    },
  ]);
  return drawn ? (
    <ErrorBoundary
      onDismiss={() => {
        close();
        setDrawn(false);
      }}
      region="the Inbox drawer"
      resetKey={`${open} ${pathname}`}
    >
      <Suspense fallback={null}>
        <LazyInboxDrawer onClose={close} open={open} />
      </Suspense>
    </ErrorBoundary>
  ) : null;
}

export const contribution = {
  id: "inbox-drawer",
  Mount: InboxDrawerMount,
  order: 20,
  place: "overlay",
} satisfies ShellMountContribution;
