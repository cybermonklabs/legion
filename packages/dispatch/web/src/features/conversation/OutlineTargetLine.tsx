import type { MouseEvent, ReactNode } from "react";

import type { Actor } from "../../api/types";
import { pageComposer, pageComposerControl } from "../../theme/classes";
import type { TextMarks } from "../ask-body/ask-text";
import { AgentName } from "../refs/AgentName";
import type { AgentStateWords } from "../refs/SessionName";

export interface OutlineTargetData {
  readonly author: Actor | undefined;
  readonly doing: string;
  readonly kind: string;
  readonly separator: string;
  readonly stateWords: AgentStateWords;
  readonly marks: TextMarks["pageChrome"];
}

/** The target's operation, author and kind, with the host's words and page marks. */
export function OutlineTargetNamed({ target }: { readonly target: OutlineTargetData }): ReactNode {
  return (
    <>
      <span {...target.marks}>{target.doing}</span>{" "}
      {target.author === undefined ? null : (
        <>
          <b className="font-semibold text-page-ink">
            <AgentName actor={target.author} author inline stateWords={target.stateWords} />
          </b>{" "}
          <span aria-hidden="true">{target.separator}</span>{" "}
        </>
      )}
      <span {...target.marks}>{target.kind}</span>
    </>
  );
}

/** The line above the box's line on the issue page that names its target - the entry a reply
 *  answers, the statement a comment is on, the comment an edit changes (`OutlineLook.target`) -
 *  cut to the line's width, and the control that ends the target, which `clearLabel` names and
 *  `mark` draws. */
export function OutlineTargetLine({
  children,
  clearLabel,
  keepFocusOnPress,
  mark,
  onClear,
}: {
  readonly children: ReactNode;
  readonly clearLabel: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  readonly mark: string;
  readonly onClear: () => void;
}): ReactNode {
  return (
    <div className={pageComposer.target} data-composer-target="">
      <span className="min-w-0 truncate">{children}</span>
      <button
        aria-label={clearLabel}
        className={`${pageComposer.targetClear} ${pageComposerControl}`}
        onClick={onClear}
        onMouseDown={keepFocusOnPress}
        type="button"
      >
        <span aria-hidden="true">{mark}</span>
      </button>
    </div>
  );
}
