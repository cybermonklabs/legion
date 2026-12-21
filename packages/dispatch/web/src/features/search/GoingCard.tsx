import { type RefObject, useLayoutEffect, useState } from "react";

import { ShortAnswerPanel } from "../going/card/AnswerPanel";
import { type CardTrial, useGoingBar } from "./useGoingBar";

export default function GoingCard({
  inputRef,
  stopRef,
  ...request
}: Omit<CardTrial, "stopped"> & {
  readonly inputRef: RefObject<HTMLInputElement | null>;
  readonly stopRef: RefObject<(() => boolean) | undefined>;
}) {
  const [trial] = useState<CardTrial>(() => request);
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
      onStop={
        stoppable
          ? () => {
              stopAnswer();
              inputRef.current?.focus();
            }
          : undefined
      }
    />
  );
}
