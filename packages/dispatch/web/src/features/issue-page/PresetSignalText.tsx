import type { ReactNode } from "react";

import { pageDecisionText, pageFailedText } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";

export interface PresetSignalLine {
  readonly preset: string;
  readonly room: string;
  readonly signal:
    | {
        readonly count: number;
        readonly flag?: { readonly count: number; readonly word: string; readonly words: string };
        readonly unit?: string;
      }
    | undefined;
}

export function PresetSignalText({
  id,
  preset,
  room,
  signal,
}: PresetSignalLine & { id?: string }): ReactNode {
  return (
    <span
      aria-hidden={signal === undefined ? true : undefined}
      className={`inline-block ${room} text-xs font-medium ${pageQuietText}`}
      data-preset-signal={preset}
      id={id}
    >
      {signal === undefined ? null : (
        <>
          <span data-author-text="" data-preset-count={preset}>
            {signal.count}
          </span>
          {signal.unit === undefined ? null : <span data-page-chrome=""> {signal.unit}</span>}
          {signal.flag === undefined ? null : (
            <span
              className={signal.flag.word === "failing" ? pageFailedText : pageDecisionText}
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
