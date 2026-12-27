import { Button } from "@legion/design/ui";
import { type RefObject, useLayoutEffect, useState } from "react";

import { ShortAnswerPanel } from "../going/card/AnswerPanel";
import { ReviewChoice, type ReviewMode } from "../going/ReviewMode";
import { type CardTrial, useGoingBar } from "./useGoingBar";

export default function GoingCard({
  input,
  inputRef,
  login,
  onOpen,
  onPropose,
  project,
  started,
  stopRef,
  words,
}: Omit<CardTrial, "stopped"> & {
  readonly inputRef: RefObject<HTMLInputElement | null>;
  readonly onOpen?: (() => void) | undefined;
  readonly onPropose?: ((mode: ReviewMode) => void) | undefined;
  readonly stopRef: RefObject<(() => boolean) | undefined>;
}) {
  const [trial] = useState<CardTrial>(() => ({ input, login, project, started, words }));
  const [mode, choose] = useState<ReviewMode>("ask");
  const { answer, recordPaintedAnswer, stoppable, stopAnswer } = useGoingBar(trial);
  useLayoutEffect(() => {
    stopRef.current = stopAnswer;
    return () => {
      stopRef.current = undefined;
    };
  }, [stopAnswer, stopRef]);
  return (
    <ShortAnswerPanel
      answer={answer}
      onPaint={recordPaintedAnswer}
      presentation={{ onOpenInPanel: onOpen }}
      onStop={
        stoppable
          ? () => {
              stopAnswer();
              inputRef.current?.focus();
            }
          : undefined
      }
    >
      {onPropose ? (
        <div className="mt-2 flex flex-wrap items-center justify-between gap-2">
          <ReviewChoice choose={choose} value={mode} />
          <Button onClick={() => onPropose(mode)} type="button" variant="secondary-compact">
            Propose changes
          </Button>
        </div>
      ) : null}
    </ShortAnswerPanel>
  );
}
