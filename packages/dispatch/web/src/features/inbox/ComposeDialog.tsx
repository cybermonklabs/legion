import { type ReactNode, useEffect, useState } from "react";
import { lastReadEnd, readsInFlight } from "../../lib/read-observation";
import { useDialog } from "../shell/useDialog";
import type { ComposeDialogBody } from "./ComposeDialogBody";

let pending: Promise<typeof ComposeDialogBody> | undefined;
let ready: typeof ComposeDialogBody | undefined;

function loadCompose(): Promise<typeof ComposeDialogBody> {
  if (pending !== undefined) return pending;
  const handleFailure = (event: Event) => {
    const payload = (event as Event & { payload?: unknown }).payload;
    if (
      payload instanceof Error &&
      /\/ComposeDialogBody(?:-[\w-]+\.js|\.tsx)\b/.test(payload.message)
    ) {
      event.preventDefault();
    }
  };
  window.addEventListener("vite:preloadError", handleFailure, true);
  pending = import("./ComposeDialogBody")
    .then(({ ComposeDialogBody }) => (ready = ComposeDialogBody))
    .catch((error: unknown) => {
      pending = undefined;
      throw error;
    })
    .finally(() => window.removeEventListener("vite:preloadError", handleFailure, true));
  return pending;
}

export function useWarmCompose(): void {
  useEffect(() => {
    if (ready !== undefined) return;
    let timer: number | undefined;
    let idle: number | undefined;
    const warm = () => {
      if (readsInFlight() > 0 || performance.now() - lastReadEnd() < 2000) {
        afterLoad();
        return;
      }
      void loadCompose().catch(() => undefined);
    };
    const afterLoad = () => {
      timer = window.setTimeout(() => {
        if (typeof window.requestIdleCallback === "function")
          idle = window.requestIdleCallback(warm);
        else warm();
      }, 2000);
    };
    // Leave the initial route resources alone, then warm offline compose when idle.
    if (document.readyState === "complete") afterLoad();
    else window.addEventListener("load", afterLoad, { once: true });
    return () => {
      window.removeEventListener("load", afterLoad);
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
