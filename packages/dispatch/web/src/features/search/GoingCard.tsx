import { Button } from "@legion/design/ui";
import { type RefObject, useLayoutEffect, useState } from "react";

import { ShortAnswerPanel } from "../going/card/AnswerPanel";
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
  readonly onPropose?: (() => void) | undefined;
  readonly stopRef: RefObject<(() => boolean) | undefined>;
}) {
  const [trial] = useState<CardTrial>(() => ({ input, login, project, started, words }));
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
        <Button onClick={onPropose} type="button" variant="secondary-compact">
          Propose changes
        </Button>
      ) : null}
    </ShortAnswerPanel>
  );
}
