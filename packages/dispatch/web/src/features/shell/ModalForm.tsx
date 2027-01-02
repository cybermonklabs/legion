import type { FormEvent, ReactNode, RefObject } from "react";

import { AppDialog, AppDialogTitle } from "../../components/AppDialog";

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
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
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
      <AppDialogTitle>{title}</AppDialogTitle>
      {children}
    </AppDialog>
  );
}
