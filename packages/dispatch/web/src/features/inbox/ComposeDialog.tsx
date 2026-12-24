import { lazy, type ReactNode, Suspense } from "react";

const ComposeDialogBody = lazy(() =>
  import("./ComposeDialogBody").then((module) => ({ default: module.ComposeDialogBody }))
);

export function ComposeDialog({ onClose }: { onClose: () => void }): ReactNode {
  return (
    <Suspense fallback={null}>
      <ComposeDialogBody onClose={onClose} />
    </Suspense>
  );
}
