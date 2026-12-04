import type { ReactNode, RefObject, SubmitEvent } from "react";

import { ComposerLateStatus } from "./ComposerLateStatus";

export function ComposerForm({
  ariaLabel,
  children,
  className,
  formRef,
  frame,
  frameRef,
  lateMessage,
  onStop,
  outlined,
  quietTone,
  showLate,
  stopping,
  submit,
}: {
  readonly ariaLabel: string;
  readonly children: ReactNode;
  readonly className: string;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly frame: string | undefined;
  readonly frameRef: RefObject<HTMLDivElement | null>;
  readonly lateMessage: string;
  readonly onStop: () => void;
  readonly outlined: boolean;
  readonly quietTone: string;
  readonly showLate: boolean;
  readonly stopping: boolean;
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
      {showLate ? (
        <ComposerLateStatus
          message={lateMessage}
          onStop={onStop}
          quietTone={quietTone}
          stopping={stopping}
        />
      ) : null}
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
