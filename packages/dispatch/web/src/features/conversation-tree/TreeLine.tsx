import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type KeyboardEvent, memo, type ReactNode, useLayoutEffect, useRef } from "react";

import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import type { RefPickerDoor } from "../refs/ref-picker";
import {
  BULLET,
  depthStyle,
  HERE_MARK,
  MARGIN_COLOUR,
  marginWord,
  ROW_ATTRIBUTE,
  rowDomId,
} from "./TreeRow";
import { kindsTyped, type Line, type LineKind } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const WRITING = dispatchWritingBox("conversation-composer", "comment");

const LINE_DOORS: readonly RefPickerDoor[] = ["all", "parties"];

const LINE_LOOK =
  "block w-full resize-none border-0 bg-transparent p-0 text-page-ink outline-none placeholder:text-page-quiet";

const LINE_FILL: Record<LineKind, string> = {
  check: "bg-page-check",
  post: "bg-page-person",
  question: "bg-page-question",
  requirement: "bg-page-statement",
};

export interface LineHands {
  type(key: string, text: string): void;
  keyDown(key: string, event: KeyboardEvent<HTMLTextAreaElement>): void;
  leave(key: string): void;
  pickKind(key: string, kind: LineKind): void;
}

export interface TreeLineProps {
  readonly line: Line;
  readonly depth: number;
  readonly parent: string | null;
  readonly position: number;
  readonly siblings: number;
  readonly selected: boolean;
  readonly tabStop: boolean;
  readonly here: boolean;
  readonly live: boolean;
  readonly kinds: readonly LineKind[];
  readonly issueKey: string;
  readonly hands: LineHands;
}

function TreeLineView({
  line,
  depth,
  parent,
  position,
  siblings,
  selected,
  tabStop,
  here,
  live,
  kinds,
  issueKey,
  hands,
}: TreeLineProps): ReactNode {
  const field = useRef<MentionFieldHandle | null>(null);
  useLayoutEffect(() => {
    if (!live) return;
    const box = field.current?.textarea();
    if (box == null) return;
    box.focus({ preventScroll: true });
    box.setSelectionRange(box.value.length, box.value.length);
    box.scrollIntoView({ block: "nearest" });
  }, [live]);
  const typed = live ? kindsTyped(line.text, kinds) : [];
  return (
    <div
      aria-level={depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`grid grid-cols-[14px_20px_minmax(0,1fr)] gap-x-1 rounded-md py-2 pr-2 outline-none @min-[600px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_7rem] @min-[900px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_9rem] ${live || selected ? "bg-page-mark" : ""} ${selected && !live ? "forced-colors:outline-2 forced-colors:-outline-offset-2 forced-colors:outline-solid" : ""}`}
      data-tree-kind={line.kind}
      data-tree-line=""
      data-tree-parent={parent ?? undefined}
      id={rowDomId(line.key)}
      role="treeitem"
      style={depthStyle(depth)}
      tabIndex={tabStop ? 0 : -1}
      {...{ [ROW_ATTRIBUTE]: line.key }}
      {...(here ? { "data-tree-here": "" } : {})}
    >
      <span className="col-start-1 row-start-1" />
      <span
        aria-hidden
        className="col-start-2 row-start-1 grid h-[22px] w-5 place-items-center max-md:h-6"
      >
        <span
          className={`grid size-4 place-items-center rounded-full ${here ? HERE_MARK : ""}`}
          {...(here ? { "data-tree-here-mark": "" } : {})}
        >
          <span className={`block size-[7px] ${BULLET[line.kind]} ${LINE_FILL[line.kind]}`} />
        </span>
      </span>
      <div
        // biome-ignore lint/plugin/literal-style: an iPhone zooms the page when a field under 16 px takes the focus, so below 768 px a row's words and its field are both 16 px
        className={`col-start-3 row-start-1 flex min-w-0 flex-wrap text-sm leading-prose max-md:text-base max-md:leading-6 ${live || line.kind === "post" ? "border-l-2 border-page-person pl-3" : ""}`}
      >
        {live ? (
          <MentionField
            body={line.text}
            doors={LINE_DOORS}
            fieldRef={field}
            issueKey={issueKey}
            label={TREE_WORDS.fieldLabel}
            labelHidden
            look={LINE_LOOK}
            onBlur={() => hands.leave(line.key)}
            onChange={(change) => hands.type(line.key, change.body)}
            onKeyDown={(event) => hands.keyDown(line.key, event)}
            writing={WRITING}
          />
        ) : (
          <span className="min-w-0 whitespace-pre-wrap text-page-ink [overflow-wrap:anywhere]">
            {line.text}
          </span>
        )}
        {typed.length === 0 ? null : (
          <span className="flex basis-full gap-1 pt-1" data-tree-kinds="">
            {typed.map((kind) => (
              <Button
                key={kind}
                onClick={() => hands.pickKind(line.key, kind)}
                onMouseDown={(event) => event.preventDefault()}
                tabIndex={-1}
                variant="ghost"
              >
                {`#${kind}`}
              </Button>
            ))}
          </span>
        )}
        {line.failed === undefined ? null : (
          <span
            className="basis-full pt-1 text-xs text-page-failed"
            data-tree-unsaved=""
            role="status"
          >
            {line.failed}
          </span>
        )}
      </div>
      <span
        aria-hidden
        className={`col-start-4 row-start-1 hidden min-w-0 truncate pl-3 text-xs leading-prose font-semibold @min-[600px]/tree:block ${MARGIN_COLOUR[line.kind]}`}
        data-tree-margin=""
      >
        {marginWord(line.kind)}
      </span>
      <span
        aria-hidden
        className={`col-start-3 row-start-2 mt-1 flex justify-end py-1 text-xs font-semibold @min-[600px]/tree:hidden ${MARGIN_COLOUR[line.kind]}`}
        data-tree-narrow-kind=""
      >
        {marginWord(line.kind) ?? "\u00a0"}
      </span>
    </div>
  );
}

export const TreeLineItem = memo(TreeLineView);
