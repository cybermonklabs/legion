import { Button, LoadingText } from "@legion/design/ui/compact";
import { type ReactNode, useEffect, useState } from "react";
import { borderDefault, card, dangerText } from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "../shell/save-before-reload";
import { useDialog } from "../shell/useDialog";
import type { ComposeDialogBody } from "./ComposeDialogBody";

const READER_ACTS = ["pointerdown", "pointermove", "keydown", "wheel", "touchstart"] as const;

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

export function useWarmCompose(): void {
  useEffect(() => {
    if (ready !== undefined) return;
    const options = { capture: true, passive: true } as const;
    const stop = () => {
      for (const act of READER_ACTS) window.removeEventListener(act, warmOnAct, options);
    };
    function warmOnAct(event: Event) {
      if (!event.isTrusted) return;
      stop();
      warmCompose();
    }
    for (const act of READER_ACTS) window.addEventListener(act, warmOnAct, options);
    return stop;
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
        <LoadingText tone="inherit">Loading New Message…</LoadingText>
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
