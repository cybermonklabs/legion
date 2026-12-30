import { type ComponentProps, lazy, type ReactNode, Suspense, useLayoutEffect } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";

export type { OpenDateMention } from "./DateMentionPicker";

const DateMentionPicker = lazy(() =>
  import("./DateMentionPicker").then((module) => ({ default: module.DateMentionPicker }))
);

function CancelDateLoad({ onClose }: { readonly onClose: () => void }): null {
  useLayoutEffect(() => {
    const abort = new AbortController();
    document.addEventListener(
      "keydown",
      (event) => {
        if (event.key !== "Escape" || inputMethodKey(event)) return;
        event.preventDefault();
        event.stopPropagation();
        onClose();
      },
      { capture: true, signal: abort.signal }
    );
    return () => abort.abort();
  }, [onClose]);
  return null;
}

export function LazyDateMentionPicker(props: ComponentProps<typeof DateMentionPicker>): ReactNode {
  return (
    <Suspense fallback={<CancelDateLoad onClose={props.onClose} />}>
      <DateMentionPicker {...props} />
    </Suspense>
  );
}
