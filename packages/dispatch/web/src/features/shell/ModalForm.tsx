import type { ReactNode, RefObject, SubmitEvent } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { AppDialog } from "./AppDialog";

export function ModalForm({
  children,
  initialFocusRef,
  noValidate,
  onCancel,
  onSubmit,
  restoreFocusTo,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  noValidate?: boolean;
  onCancel: () => void;
  onSubmit: (event: SubmitEvent<HTMLFormElement>) => void;
  restoreFocusTo?: () => HTMLElement | undefined;
  title: string;
}): ReactNode {
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={initialFocusRef}
      label={title}
      onClose={onCancel}
      placement="top"
      render={<form noValidate={noValidate} onSubmit={onSubmit} />}
      restoreFocusTo={restoreFocusTo}
      width="lg"
    >
      <h2 className={`text-xl font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}>
        {title}
      </h2>
      {children}
    </AppDialog>
  );
}
