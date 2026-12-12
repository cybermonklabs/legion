import { Button } from "@legion/design";
import type { MouseEvent, ReactNode } from "react";

import type { Actor } from "../../api/types";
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
          <b className="text-text">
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
    <div
      className="flex min-w-0 max-w-full items-center gap-2 self-start rounded-control bg-surface-hover pl-2 type-meta text-text-muted"
      data-composer-target=""
    >
      <span className="min-w-0 truncate">{children}</span>
      <Button
        aria-label={clearLabel}
        className="flex-none"
        iconOnly
        onClick={onClear}
        onMouseDown={keepFocusOnPress}
        type="button"
        variant="ghost"
      >
        <span aria-hidden="true">{mark}</span>
      </Button>
    </div>
  );
}
