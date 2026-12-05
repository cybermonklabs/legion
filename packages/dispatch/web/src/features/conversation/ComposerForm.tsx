import type { ComponentProps, ReactNode, RefObject, SubmitEvent } from "react";

import { ARM_ON_PRESS } from "../../components/focus-place";
import { ComposerLateStatus } from "./ComposerLateStatus";

export function ComposerForm({
  ariaLabel,
  children,
  className,
  formRef,
  frame,
  frameRef,
  heldSend,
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
  /** Arms the form's focus hand-off on a press (`MentionComposerProps.heldSend`). */
  readonly heldSend: boolean;
  readonly late: ComponentProps<typeof ComposerLateStatus> | undefined;
  readonly outlined: boolean;
  readonly submit: (event: SubmitEvent<HTMLFormElement>) => void;
}): ReactNode {
  const form = (
    <form
      aria-label={ariaLabel}
      className={className}
      // Today's composer carries a mark of its own, which the audits of
      // `e2e/header-ask-card.e2e.ts` read its Send by: the control stood 36 px tall on a
      // desktop against the design language's 28 px, and no audited part held it (the triage's
      // item 29).
      data-comment-composer={outlined ? undefined : ""}
      data-issue-composer={outlined ? "" : undefined}
      {...(heldSend ? ARM_ON_PRESS : undefined)}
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
