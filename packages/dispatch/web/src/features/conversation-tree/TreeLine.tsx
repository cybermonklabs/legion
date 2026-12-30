import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type KeyboardEvent, memo, type ReactNode, useLayoutEffect, useRef } from "react";

import { bgTransparent } from "../../theme/classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import type { RefPickerDoor, RefPickerRow } from "../refs/ref-picker";
import {
  BULLET,
  depthStyle,
  HERE_MARK,
  MARGIN_COLOUR,
  marginWord,
  ROW_ATTRIBUTE,
  ROW_SPACE,
  rowDomId,
  SELECTED_FILL,
} from "./TreeRow";
import { kindsTyped, type Line, type LineKind, saysNeedsFailsWhen } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const WRITING = dispatchWritingBox("conversation-composer", "comment");

const LINE_DOORS: readonly RefPickerDoor[] = ["all", "parties"];

const LINE_LOOK = `block w-full resize-none border-0 ${bgTransparent} p-0 text-page-ink outline-none placeholder:text-page-quiet`;

/** True where the caret stands at the end of the words, so a press of ArrowDown leaves them. */
function endOf(event: KeyboardEvent<HTMLTextAreaElement>): boolean {
  const box = event.currentTarget;
  return box.selectionStart === box.value.length && box.selectionEnd === box.value.length;
}

function sizesToContent(): boolean {
  return typeof CSS !== "undefined" && CSS.supports?.("field-sizing", "content") === true;
}

const LINE_FILL: Record<LineKind, string> = {
  check: "bg-page-check",
  post: "bg-page-person",
  question: "bg-page-question",
  requirement: "bg-page-statement",
};

export interface LineHands {
  type(key: string, text: string): void;
  typeNegative(key: string, text: string): void;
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
  /** The tree's own requirements and checks, which [[ offers beside what search finds. */
  readonly pickRows: readonly RefPickerRow[];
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
  pickRows,
}: TreeLineProps): ReactNode {
  const field = useRef<MentionFieldHandle | null>(null);
  const negative = useRef<HTMLTextAreaElement | null>(null);
  /** A check holds two fields, so the line is left only once the focus stands outside both. */
  const going = useRef<number | undefined>(undefined);
  const leaveSoon = (): void => {
    window.clearTimeout(going.current);
    going.current = window.setTimeout(() => hands.leave(line.key), 0);
  };
  const stay = (): void => window.clearTimeout(going.current);
  useLayoutEffect(() => () => window.clearTimeout(going.current), []);
  /** The Fails when field grows with its words, as the words field does. A browser that cannot
      size a field to its content is given the height its words take. */
  const checkOpen = live && line.kind === "check";
  useLayoutEffect(() => {
    const box = negative.current;
    if (!checkOpen || box === null || sizesToContent()) return;
    box.style.height = "auto";
    if (box.scrollHeight > 0 && line.negative !== undefined) {
      box.style.height = `${box.scrollHeight}px`;
    }
  }, [checkOpen, line.negative]);
  useLayoutEffect(() => {
    if (!live) return;
    const box = field.current?.textarea();
    if (box == null) return;
    box.focus({ preventScroll: true });
    box.setSelectionRange(box.value.length, box.value.length);
    box.scrollIntoView({ block: "nearest" });
  }, [live]);
  /** A line already saved holds a comment on the server, so no kind is offered for it. */
  const typed = live && line.stored === undefined ? kindsTyped(line.text, kinds) : [];
  return (
    <div
      aria-level={depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`grid grid-cols-[14px_20px_minmax(0,1fr)] gap-x-1 rounded-md ${ROW_SPACE} pr-2 outline-none @min-[600px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_7rem] @min-[900px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_9rem] ${live || selected ? SELECTED_FILL : ""} ${selected && !live ? "forced-colors:outline-2 forced-colors:-outline-offset-2 forced-colors:outline-solid" : ""}`}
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
        // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css), and the words of a row are drawn at that size there too
        className={`col-start-3 row-start-1 flex min-w-0 flex-wrap text-sm leading-prose max-xl:text-base max-xl:leading-6 ${live || line.kind === "post" ? "border-l-2 border-page-person pl-2.5" : ""}`}
        /* The same column as a saved row's words, and marked as such: on a touch screen the words
           of a row stand 8 px further in, and the line a writer types in must stand there too, so
           nothing moves when the line saves itself and the row takes its place. */
        data-tree-words=""
      >
        {live ? (
          <MentionField
            body={line.text}
            doors={LINE_DOORS}
            extraRows={pickRows}
            fieldRef={field}
            issueKey={issueKey}
            label={TREE_WORDS.fieldLabel}
            labelHidden
            look={LINE_LOOK}
            onBlur={leaveSoon}
            onChange={(change) => hands.type(line.key, change.body)}
            onFocus={stay}
            onKeyDown={(event) => {
              const down = event.key === "ArrowDown";
              /** A check is not written until it says how its run is shown able to fail, so at the
                  end of its words Enter goes on to that field, where Enter ends the check. */
              const on = event.key === "Enter" && !event.shiftKey && line.text.trim() !== "";
              if (line.kind === "check" && (down || on) && endOf(event)) {
                event.preventDefault();
                negative.current?.focus();
                return;
              }
              hands.keyDown(line.key, event);
            }}
            pickerFloats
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
        {line.kind !== "check" || !live ? null : (
          // biome-ignore lint/plugin/native-control: the check's Fails-when line written as plain row text; the design field draws a box around it
          <textarea
            aria-label={TREE_WORDS.fields.failsWhen}
            className={`${LINE_LOOK} basis-full pt-1 text-xs field-sizing-content`}
            data-tree-negative=""
            onBlur={leaveSoon}
            onFocus={stay}
            ref={negative}
            onChange={(event) => hands.typeNegative(line.key, event.target.value)}
            onKeyDown={(event) => {
              const box = event.currentTarget;
              const firstLine = !box.value.slice(0, box.selectionStart).includes("\n");
              if (event.key === "ArrowUp" && firstLine) {
                event.preventDefault();
                field.current?.textarea()?.focus();
                return;
              }
              /** Shift+Enter writes a new line in the field; Enter alone ends the check. */
              if (event.key === "Enter" && event.shiftKey) return;
              if (event.key !== "Enter" && event.key !== "Escape") return;
              event.preventDefault();
              stay();
              hands.leave(line.key);
            }}
            placeholder={TREE_WORDS.failsWhen}
            rows={1}
            value={line.negative ?? ""}
          />
        )}
        {!saysNeedsFailsWhen(line) ? null : (
          <span
            className="basis-full pt-1 text-xs font-semibold text-page-waiting-text"
            data-tree-needs=""
            role="status"
          >
            {TREE_WORDS.needsFailsWhen}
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
