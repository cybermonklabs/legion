import { lazy } from "react";

import type { InboxDrawer } from "./InboxDrawer";

let loading: Promise<{ default: typeof InboxDrawer }> | undefined;

export function preloadInboxDrawer(): Promise<{ default: typeof InboxDrawer }> {
  if (loading === undefined) {
    loading = import("./inbox-surface").then((module) => ({ default: module.InboxDrawer }));
    // React handles a chunk failure when the reader actually opens the drawer.
    void loading.catch(() => undefined);
  }
  return loading;
}

export const LazyInboxDrawer = lazy(preloadInboxDrawer);
