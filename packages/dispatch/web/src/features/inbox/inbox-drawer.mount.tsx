import { type ReactNode, Suspense, useCallback, useState } from "react";
import { useLocation } from "react-router-dom";

import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { routeIsInbox } from "../refs/page-routes";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { useKeymap } from "../shell/keymap";
import { useCloseOnNavigation } from "../shell/useDialog";
import { LazyInboxDrawer, preloadInboxDrawer } from "./inbox-drawer-loader";

function InboxDrawerMount(): ReactNode {
  const [open, setOpen] = useShellMount("inbox-drawer");
  // The drawer's code loads when it first opens, and the drawer stays drawn, closed, after that.
  const [opened, setOpened] = useState(open);
  if (open && !opened) setOpened(true);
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
        setOpen((was) => !was);
      },
      when: () => !routeIsInbox(pathname),
    },
  ]);
  if (!opened) return null;
  return (
    <ErrorBoundary region="the Inbox drawer" resetKey={pathname}>
      <Suspense fallback={null}>
        <LazyInboxDrawer onClose={close} open={open} />
      </Suspense>
    </ErrorBoundary>
  );
}

export const contribution = {
  id: "inbox-drawer",
  order: 20,
  place: "overlay",
  Mount: InboxDrawerMount,
} satisfies ShellMountContribution;
