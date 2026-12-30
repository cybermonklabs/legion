import type { ReactNode } from "react";

import { pageDecisionText, pageFailedText } from "../theme/classes";
import { pageQuietText } from "../theme/shell-classes";

type FlagTone = "decision" | "failed";

const FLAG_TEXT: Readonly<Record<FlagTone, string>> = {
  decision: pageDecisionText,
  failed: pageFailedText,
};

export interface CountSignalLine {
  readonly name: string;
  readonly room: string;
  readonly signal:
    | {
        readonly count: number;
        readonly flag?: {
          readonly count: number;
          readonly tone: FlagTone;
          readonly word: string;
          readonly words: string;
        };
        readonly unit?: string;
      }
    | undefined;
}

export function CountSignal({
  id,
  name,
  room,
  signal,
}: CountSignalLine & { id?: string }): ReactNode {
  return (
    <span
      aria-hidden={signal === undefined ? true : undefined}
      className={`inline-block ${room} text-xs font-medium ${pageQuietText}`}
      data-preset-signal={name}
      id={id}
    >
      {signal === undefined ? null : (
        <>
          <span data-author-text="" data-preset-count={name}>
            {signal.count}
          </span>
          {signal.unit === undefined ? null : <span data-page-chrome=""> {signal.unit}</span>}
          {signal.flag === undefined ? null : (
            <span
              className={FLAG_TEXT[signal.flag.tone]}
              data-page-chrome=""
              data-preset-flag={signal.flag.word}
            >
              {" · "}
              <span data-author-text="">{signal.flag.count}</span> {signal.flag.words}
            </span>
          )}
        </>
      )}
    </span>
  );
}
