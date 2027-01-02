import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type KeyboardEvent, memo, type ReactNode, useLayoutEffect, useRef } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { bgTransparent, lineBoxFlush } from "../../theme/classes";
import { AskOptionList } from "../ask-body/AskOptionList";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import type { RefPickerDoor, RefPickerRow } from "../refs/ref-picker";
import { ROW_ATTRIBUTE } from "./row-name";
import { TreeOptions } from "./TreeAnswer";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";
import { TreeLineBullet } from "./TreeLineBullet";
import { BULLET, depthStyle, ROW_GRID, ROW_SPACE, rowDomId, SELECTED_FILL } from "./TreeRow";
import { TreeLineLabel } from "./TreeRowLabel";
import { kindsTyped, optionTyped } from "./tree-line-kinds";
import { useLineNow } from "./tree-line-now";
import { holdsNoWords, type Line, type LineKind, saysNeedsFailsWhen } from "./tree-lines";
import { type PointMark, pointLook } from "./tree-point";
import { TREE_WORDS } from "./tree-words";

const WRITING = dispatchWritingBox("conversation-composer", "comment");

const LINE_DOORS: readonly RefPickerDoor[] = ["all", "parties"];

const LINE_LOOK = `w-full min-w-0 text-page-ink ${lineBoxFlush}`;

const CHECK_LOOK = `block w-full resize-none border-0 ${bgTransparent} p-0 text-page-ink outline-none placeholder:text-page-quiet`;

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
  holdDatePicker(key: string, open: boolean): void;
  typeNegative(key: string, text: string): void;
  keyDown(key: string, event: KeyboardEvent<HTMLTextAreaElement>): void;
  leave(key: string): void;
  pickKind(key: string, kind: LineKind): void;
  takesOption(key: string): boolean;
  pickOption(key: string): void;
  menuItems(key: string): readonly BulletItem[];
  menuAct(key: string, act: BulletAct): void;
  closeMenu(key: string): void;
}

export interface TreeLineProps {
  readonly line: Line;
  readonly depth: number;
  readonly parent: string | null;
  readonly position: number;
  readonly siblings: number;
  readonly selected: boolean;
  readonly tabStop: boolean;
  readonly here: PointMark | undefined;
  readonly live: boolean;
  readonly maySettle: boolean;
  readonly kinds: readonly LineKind[];
  readonly issueKey: string;
  readonly hands: LineHands;
  readonly pickRows: readonly RefPickerRow[];
  readonly menuItems: readonly BulletItem[];
  readonly menuOpen: boolean;
}

function TreeLineView({
  line: drawn,
  depth,
  parent,
  position,
  siblings,
  selected,
  tabStop,
  here,
  live: chosen,
  maySettle,
  kinds,
  issueKey,
  hands,
  pickRows,
  menuItems,
  menuOpen,
}: TreeLineProps): ReactNode {
  const line = useLineNow(drawn.key) ?? drawn;
  const waits = drawn.failed === TREE_WORDS.notes.waitsForReopening;
  const live = chosen && !waits;
  const field = useRef<MentionFieldHandle | null>(null);
  const negative = useRef<HTMLTextAreaElement | null>(null);
  const going = useRef<number | undefined>(undefined);
  const leaveSoon = (): void => {
    window.clearTimeout(going.current);
    going.current = window.setTimeout(() => hands.leave(line.key), 0);
  };
  const stay = (): void => window.clearTimeout(going.current);
  useLayoutEffect(() => () => window.clearTimeout(going.current), []);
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
  const point = pointLook(here);
  const typed = live && line.stored === undefined ? kindsTyped(line.text, kinds) : [];
  const option =
    live &&
    line.stored === undefined &&
    optionTyped(line.text) !== undefined &&
    hands.takesOption(line.key);
  return (
    <div
      aria-level={depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`${ROW_GRID} rounded-md ${ROW_SPACE} pr-2 outline-none ${live || selected ? SELECTED_FILL : ""} ${selected && !live ? "forced-colors:outline-2 forced-colors:-outline-offset-2 forced-colors:outline-solid" : ""}`}
      data-tree-kind={line.kind}
      data-tree-line=""
      data-tree-parent={parent ?? undefined}
      id={rowDomId(line.key)}
      role="treeitem"
      style={depthStyle(depth)}
      tabIndex={tabStop ? 0 : -1}
      {...{ [ROW_ATTRIBUTE]: line.key }}
      {...point.row}
    >
      <span className="col-start-1 row-start-1" />
      <TreeLineBullet hands={hands} items={menuItems} line={line} open={menuOpen}>
        <span
          className={`grid size-4 place-items-center rounded-full ${point.ring}`}
          {...point.bullet}
        >
          <span className={`block size-[7px] ${BULLET[line.kind]} ${LINE_FILL[line.kind]}`} />
        </span>
      </TreeLineBullet>
      <div
        // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css), and the words of a row are drawn at that size there too
        className={`col-start-3 row-start-1 flex min-w-0 flex-wrap text-sm leading-prose max-xl:text-base max-xl:leading-6`}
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
            onDatePickerOpenChange={(open) => hands.holdDatePicker(line.key, open)}
            onFocus={stay}
            onKeyDown={(event) => {
              const down = event.key === "ArrowDown";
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
            {line.kind === "check" && line.text.trim() === "" && !holdsNoWords(line)
              ? `${TREE_WORDS.failsWhen} ${line.negative}`
              : line.text}
          </span>
        )}
        {line.kind === "question" ? (
          <TreeOptions
            answer={undefined}
            askId={line.stored?.kind === "ask" ? line.stored.id : line.key}
            issueKey={issueKey}
          />
        ) : null}
        {line.options === undefined ? null : (
          <div className="basis-full">
            <AskOptionList
              options={[...line.options, { label: ASK_FORM_WORDS.other }]}
              quiet
              selected={[]}
            />
          </div>
        )}
        {typed.length === 0 && !option ? null : (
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
            {option ? (
              <Button
                onClick={() => hands.pickOption(line.key)}
                onMouseDown={(event) => event.preventDefault()}
                tabIndex={-1}
                variant="ghost"
              >
                {TREE_WORDS.optionTag}
              </Button>
            ) : null}
          </span>
        )}
        {line.kind !== "check" || !live ? null : (
          // biome-ignore lint/plugin/native-control: the check's Fails-when line written as plain row text; the design field draws a box around it
          <textarea
            aria-label={TREE_WORDS.fields.failsWhen}
            className={`${CHECK_LOOK} basis-full pt-1 text-xs field-sizing-content`}
            data-tree-negative=""
            onBlur={leaveSoon}
            onFocus={stay}
            ref={negative}
            onChange={(event) => hands.typeNegative(line.key, event.target.value)}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              const box = event.currentTarget;
              const firstLine = !box.value.slice(0, box.selectionStart).includes("\n");
              if (event.key === "ArrowUp" && firstLine) {
                event.preventDefault();
                field.current?.textarea()?.focus();
                return;
              }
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
        {drawn.failed === undefined ? null : (
          <span
            className={`basis-full pt-1 text-xs ${waits ? "text-page-quiet" : "text-page-failed"}`}
            data-tree-unsaved=""
            role="status"
          >
            {drawn.failed}
          </span>
        )}
      </div>
      <TreeLineLabel kind={line.kind} maySettle={maySettle} />
    </div>
  );
}

export const TreeLineItem = memo(TreeLineView);
