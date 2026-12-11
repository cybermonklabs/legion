import type { ComponentProps, ReactNode, Ref, RefObject, SubmitEvent } from "react";

import { ARM_ON_PRESS } from "../../components/focus-place";
import type { usePressCapture } from "../../lib/usePressCapture";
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
  pillsHold,
  pressCapture,
  submit,
}: {
  readonly ariaLabel: string;
  readonly children: ReactNode;
  readonly className: string;
  /** The form's ref, a callback that tracks the form so the Inbox can land the focus if the form
   *  goes while the reader's own send is out, as when another write takes its row away
   *  (`useSendFormRef`); the reader's own reply keeps its row. */
  readonly formRef: Ref<HTMLFormElement>;
  readonly frame: string | undefined;
  readonly frameRef: RefObject<HTMLDivElement | null>;
  /** Arms the form's focus hand-off on a press (`MentionComposerProps.heldSend`). */
  readonly heldSend: boolean;
  readonly late: ComponentProps<typeof ComposerLateStatus> | undefined;
  readonly outlined: boolean;
  /** Holds the draft's pills as they are drawn through a press that begins in the form, until its
   *  click has run (`DraftPills`' `holdOn`); empty where the box draws no pills. */
  readonly pillsHold: RefObject<(() => void) | undefined>;
  /** Keeps the press that submits the form, for the timed comment's mark (`usePressCapture`). */
  readonly pressCapture: Pick<
    ReturnType<typeof usePressCapture>,
    "onClickCapture" | "onKeyDownCapture"
  >;
  readonly submit: (event: SubmitEvent<HTMLFormElement>) => void;
}): ReactNode {
  const form = (
    <form
      aria-label={ariaLabel}
      className={className}
      data-issue-composer={outlined ? "" : undefined}
      {...(heldSend ? ARM_ON_PRESS : undefined)}
      onClickCapture={(event) => {
        if (heldSend) ARM_ON_PRESS.onClickCapture(event);
        pressCapture.onClickCapture(event);
      }}
      onKeyDownCapture={(event) => {
        if (heldSend) ARM_ON_PRESS.onKeyDownCapture(event);
        pressCapture.onKeyDownCapture(event);
      }}
      onPointerDownCapture={() => pillsHold.current?.()}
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
