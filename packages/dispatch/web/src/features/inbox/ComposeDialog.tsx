import { type ReactNode, useEffect, useState } from "react";
import { lastReadEnd, readsInFlight } from "../../lib/read-observation";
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
      const warm = () => void loadCompose().catch(() => undefined);
      if (typeof window.requestIdleCallback === "function") idle = window.requestIdleCallback(warm);
      else warm();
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
  const dialog = useDialog<HTMLDivElement>({ onClose, open: Body === undefined });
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
    <div
      aria-label="New message"
      aria-modal="true"
      className="fixed inset-0 z-50 grid place-items-center bg-black/50"
      ref={dialog.containerRef}
      role="dialog"
    >
      <div className="rounded-lg bg-surface p-4 text-ink">
        {view.failed ? (
          <p role="alert">
            Could not load New Message. Check your connection, then reload the page and try again.
          </p>
        ) : (
          <p role="status">Loading New Message…</p>
        )}
        <button onClick={onClose} type="button">
          Close
        </button>
        {view.failed ? (
          <button onClick={() => window.location.reload()} type="button">
            Reload to retry
          </button>
        ) : null}
      </div>
    </div>
  );
}
