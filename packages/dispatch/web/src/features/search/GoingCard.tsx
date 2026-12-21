import { ShortAnswerPanel } from "../going/card/AnswerPanel";
import { type CardTrial, useGoingBar } from "./useGoingBar";

export default function GoingCard({
  focusSearch,
  trial,
}: {
  readonly focusSearch: () => void;
  readonly trial: CardTrial;
}) {
  const { answer, recordPaintedAnswer, stoppable, stopAnswer } = useGoingBar(trial);
  return (
    <ShortAnswerPanel
      answer={answer}
      onPaint={recordPaintedAnswer}
      onStop={
        stoppable
          ? () => {
              stopAnswer();
              focusSearch();
            }
          : undefined
      }
    />
  );
}
