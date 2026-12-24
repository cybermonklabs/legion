import { Button } from "@legion/design/ui";
import { type ReactNode, useEffect, useState } from "react";
import { lastReadEnd, readsInFlight } from "../../lib/read-observation";
import { borderDefault, card, dangerText } from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "../shell/save-before-reload";
import { useDialog } from "../shell/useDialog";
import type { ComposeDialogBody } from "./ComposeDialogBody";

const NETWORK_QUIET_MS = 3_000;

let pending: Promise<typeof ComposeDialogBody> | undefined;
let ready: typeof ComposeDialogBody | undefined;

function loadCompose(): Promise<typeof ComposeDialogBody> {
  pending ??= import("./ComposeDialogBody")
    .then(({ ComposeDialogBody }) => (ready = ComposeDialogBody))
    .catch((error: unknown) => {
      pending = undefined;
      throw error;
    });
  return pending;
}

export function warmCompose(): void {
  void loadCompose().catch(() => undefined);
}

function observeResourceEnds(): { last: () => number; stop: () => void } {
  let last = Number.NEGATIVE_INFINITY;
  if (
    typeof PerformanceObserver === "undefined" ||
    PerformanceObserver.supportedEntryTypes?.includes("resource") !== true
  ) {
    return { last: () => last, stop: () => undefined };
  }
  const observer = new PerformanceObserver((list) => {
    for (const entry of list.getEntries() as PerformanceResourceTiming[]) {
      last = Math.max(last, entry.responseEnd);
    }
  });
  observer.observe({ buffered: true, type: "resource" });
  return { last: () => last, stop: () => observer.disconnect() };
}

export function useWarmCompose(): void {
  useEffect(() => {
    if (ready !== undefined) return;
    const resources = observeResourceEnds();
    let timer: number | undefined;
    let idle: number | undefined;
    const settle = () => {
      const quiet = performance.now() - Math.max(lastReadEnd(), resources.last());
      if (readsInFlight() > 0 || quiet < NETWORK_QUIET_MS) {
        timer = window.setTimeout(settle, Math.max(250, NETWORK_QUIET_MS - quiet));
        return;
      }
      resources.stop();
      if (typeof window.requestIdleCallback === "function") {
        idle = window.requestIdleCallback(warmCompose);
      } else warmCompose();
    };
    if (document.readyState === "complete") settle();
    else window.addEventListener("load", settle, { once: true });
    return () => {
      resources.stop();
      window.removeEventListener("load", settle);
      window.clearTimeout(timer);
      if (idle !== undefined) window.cancelIdleCallback(idle);
    };
  }, []);
}

export function ComposeDialog({ onClose }: { onClose: () => void }): ReactNode {
  const [view, setView] = useState<{ body?: typeof ComposeDialogBody; failed?: true }>(() =>
    ready === undefined ? {} : { body: ready }
  );
  const Body = view.body;
  const reload = usePersonReload();
  const panel = useDialog<HTMLElement>({ onClose, open: Body === undefined });
  useEffect(() => {
    if (Body !== undefined) return;
    let watching = true;
    void loadCompose().then(
      (body) => {
        if (watching) setView({ body });
      },
      () => {
        if (watching) setView({ failed: true });
      }
    );
    return () => {
      watching = false;
    };
  }, [Body]);
  if (Body !== undefined) return <Body onClose={onClose} />;
  return (
    <section
      aria-label="New message"
      className={`fixed left-1/2 top-1/2 z-(--layer-modal) -translate-x-1/2 -translate-y-1/2 space-y-3 rounded-lg border p-4 shadow-lg ${card} ${borderDefault}`}
      ref={panel.containerRef}
    >
      {view.failed ? (
        <p role="alert">
          Could not load New Message. Check your connection, then reload the page and try again.
        </p>
      ) : (
        <p role="status">Loading New Message…</p>
      )}
      {reload.held ? (
        <p className={`text-sm ${dangerText}`} role="status">
          {UNSAVED_HOLD_WORDS}
        </p>
      ) : null}
      <Button onClick={onClose}>Close</Button>
      {view.failed ? <Button onClick={reload.press}>Reload to retry</Button> : null}
    </section>
  );
}
