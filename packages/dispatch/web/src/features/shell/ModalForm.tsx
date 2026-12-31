import type { FormEvent, ReactNode, RefObject } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card } from "../../theme/shell-classes";
import { useDialog } from "./useDialog";

export function ModalForm({
  children,
  initialFocusRef,
  noValidate,
  onCancel,
  onSubmit,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  noValidate?: boolean;
  onCancel: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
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
          noValidate={noValidate}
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
