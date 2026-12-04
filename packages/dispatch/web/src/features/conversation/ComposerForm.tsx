import type { ReactNode, RefObject, SubmitEvent } from "react";

import { ComposerLateStatus } from "./ComposerLateStatus";

export function ComposerForm({
  ariaLabel,
  children,
  className,
  formRef,
  frame,
  frameRef,
  late,
  outlined,
  submit,
}: {
  readonly ariaLabel: string;
  readonly children: ReactNode;
  readonly className: string;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly frame: string | undefined;
  readonly frameRef: RefObject<HTMLDivElement | null>;
  readonly late?: {
    readonly message: string;
    readonly onStop: () => void;
    readonly quietTone: string;
    readonly stopping: boolean;
  };
  readonly outlined: boolean;
  readonly submit: (event: SubmitEvent<HTMLFormElement>) => void;
}): ReactNode {
  const form = (
    <form
      aria-label={ariaLabel}
      className={className}
      data-issue-composer={outlined ? "" : undefined}
      onSubmit={submit}
      ref={formRef}
    >
      {children}
      {late === undefined ? null : <ComposerLateStatus {...late} />}
    </form>
  );
  return frame === undefined ? (
    form
  ) : (
    <div className={frame} ref={frameRef}>
      {form}
    </div>
  );
}
