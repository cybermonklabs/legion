import type { ComponentProps, ReactNode, Ref, RefObject, SubmitEvent } from "react";

import { ARM_ON_PRESS } from "../../components/focus-place";
import { FOOT_COMPOSER_FRAME_BOUND } from "../../hooks/useFootInset";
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
      // Today's composer carries a mark of its own, which the audits of
      // `e2e/header-ask-card.e2e.ts` read its Send by: the control stood 36 px tall on a
      // desktop against the design language's 28 px, and no audited part held it (the triage's
      // item 29).
      data-comment-composer={outlined ? undefined : ""}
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
      onSubmit={submit}
      ref={formRef}
    >
      {children}
      {late === undefined ? null : <ComposerLateStatus {...late} />}
    </form>
  );
  if (frame === undefined) return form;
  // A frame that holds the composer at the foot of the screen scrolls it past its bound
  // (`FOOT_COMPOSER_FRAME_BOUND`). Firefox makes a box that scrolls and holds controls a Tab stop
  // of its own, which Chromium and WebKit do not: -1 takes that stop away, while the composer's
  // field and controls still take the focus by Tab and are scrolled into view. Every other frame
  // a host hands (a card's, a block's, a margin) does not scroll and keeps no tab index.
  return (
    <div
      className={frame}
      ref={frameRef}
      tabIndex={frame.includes(FOOT_COMPOSER_FRAME_BOUND) ? -1 : undefined}
    >
      {form}
    </div>
  );
}
