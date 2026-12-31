import type { ComponentProps, ReactNode, Ref, RefObject, SubmitEvent } from "react";

import { ARM_ON_PRESS } from "../../components/focus-place";
import { FOOT_COMPOSER_FRAME_BOUND } from "../../hooks/useFootInset";
import type { HeldPress } from "../../hooks/useHeldThroughPress";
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
  readonly formRef: Ref<HTMLFormElement>;
  readonly frame: string | undefined;
  readonly frameRef: RefObject<HTMLDivElement | null>;
  readonly heldSend: boolean;
  readonly late: Omit<ComponentProps<typeof ComposerLateStatus>, "outlined"> | undefined;
  readonly outlined: boolean;
  readonly pillsHold: RefObject<((press: HeldPress) => void) | undefined>;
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
      onPointerDownCapture={(press) => pillsHold.current?.(press)}
      onSubmit={submit}
      ref={formRef}
    >
      {children}
      {late === undefined ? null : <ComposerLateStatus {...late} outlined={outlined} />}
    </form>
  );
  if (frame === undefined) return form;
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
