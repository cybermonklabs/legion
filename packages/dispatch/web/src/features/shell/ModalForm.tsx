import type { FormEvent, ReactNode, RefObject } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card } from "../../theme/shell-classes";
import { useDialog } from "./useDialog";

/**
 * The page's small modal form: it traps the focus, closes on Escape and on the backdrop, and
 * gives the focus back to the control that opened it (`useDialog`). 512 px wide from `xl`, the
 * whole width below it. Its title wraps rather than being cut, so a long name stays whole in it:
 * a phone has no hover to show a name cut short.
 */
export function ModalForm({
  children,
  initialFocusRef,
  onCancel,
  onSubmit,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  onCancel: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  /** The dialog's own heading and accessible name. */
  title: string;
}): ReactNode {
  const dialog = useDialog<HTMLFormElement>({ initialFocusRef, onClose: onCancel, open: true });
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onCancel} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <form
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          onSubmit={onSubmit}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2
            className={`text-base font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}
          >
            {title}
          </h2>
          {children}
        </form>
      </div>
    </>
  );
}
