import { Button, innermostModal, NOTICE_LAYER } from "@legion/design/ui";
import { type ComponentProps, type ReactNode, useRef } from "react";

import { focusOwnStop } from "../../components/focus-place";
import { type FootLayer, useFootInset } from "../../hooks/useFootInset";
import { focusOnDocument } from "../../lib/roving";
import { surfaceBg } from "../../theme/shell-classes";

const FOOT_NOTICE_ATTRIBUTE = "data-foot-notice";

export function FootNotice({
  className,
  layer,
  ...section
}: Omit<ComponentProps<"section">, "ref"> & { readonly layer: FootLayer }): ReactNode {
  const ref = useRef<HTMLElement>(null);
  useFootInset(ref, true, layer);
  return (
    <section
      {...section}
      {...{ [FOOT_NOTICE_ATTRIBUTE]: "" }}
      className={`fixed right-4 bottom-[calc(var(--foot-layer-inset,0px)_+_1rem)] left-4 ${NOTICE_LAYER} mx-auto max-w-md rounded-lg border p-3 shadow-lg ${surfaceBg} ${className}`}
      ref={ref}
    />
  );
}

export function DismissNotice({
  label,
  onDismiss,
}: {
  readonly label?: string;
  readonly onDismiss: () => void;
}): ReactNode {
  return (
    <Button
      aria-label={label}
      onClick={(event) => {
        const modal = innermostModal();
        const notice = event.currentTarget.closest(`[${FOOT_NOTICE_ATTRIBUTE}]`);
        const focusHere = focusOnDocument() || notice?.contains(document.activeElement);
        if (modal !== null && focusHere) focusOwnStop(modal);
        onDismiss();
      }}
      type="button"
      variant="ghost"
    >
      Dismiss
    </Button>
  );
}
