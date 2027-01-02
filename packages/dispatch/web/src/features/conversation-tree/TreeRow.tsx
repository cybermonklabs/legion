import type { Actor } from "@legion/contracts";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { InlineTextarea } from "@legion/design/ui";
import {
  type ComponentPropsWithRef,
  type CSSProperties,
  memo,
  type ReactNode,
  type Ref,
  type RefObject,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Timestamp } from "../../components/list/age";
import { type NearCards, useCardNear } from "../../lib/near-cards";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { MarkdownBody } from "../refs/MarkdownBody";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { QuotableText } from "../threads/SelectedWordsBar";
import { closedOf, isProposalKind, isRemoved, type TreeRow as Row, type RowKind } from "./assemble";
import { ChosenLabels } from "./ChosenLabels";
import { checkFields, fieldLabel } from "./check-fields";
import type { NodePlace } from "./conversation-wire";
import { ROW_ATTRIBUTE } from "./row-name";
import { ANSWER_ACTIONS, TreeAnswer, TreeOptions } from "./TreeAnswer";
import { type BulletAct, type BulletItem, TreeBulletMenu } from "./TreeBulletMenu";
import { TreeDecided } from "./TreeDecided";
import { TreeMentionFailures } from "./TreeMentionFailures";
import { ACT_BOX, closedKind, TreeRowLabel } from "./TreeRowLabel";
import { type MenuTakeBack, TreeRowTakeBack, TreeTakenBackHistory } from "./TreeTakenBack";
import { KeptRoomsOfView, keepActionsRoom, keptRoomOf } from "./tree-actions-room";
import { kindsUnder } from "./tree-lines";
import { NodeActor } from "./tree-names";
import { type PointMark, pointLook } from "./tree-point";
import { type ThreadMark, TreeThreadRead } from "./tree-thread-read";
import { stateWord, TREE_WORDS } from "./tree-words";

export type RowAct = "accept" | "edit" | "reject";

export interface RowHands {
  act(id: string, act: RowAct): void;
  quote(id: string, blocks: readonly string[]): void;
  menuAct(id: string, act: BulletAct): void;
  closeMenu(id: string): void;
  draft(id: string, text: string): void;
  holdDatePicker(id: string, open: boolean): void;
  leave(id: string): void;
  stopAnswer(id: string): void;
  answerAgain(id: string, focus: boolean): void;
}

export interface ServedRow {
  readonly id: string;
  readonly words: string;
}

function DocumentQuote({ on }: { readonly on: NodePlace }): ReactNode {
  const route = on.document === undefined ? undefined : parseDispatchReference(on.document);
  const href = route === undefined ? undefined : referenceHref(route);
  return (
    <span
      className={`mb-1 flex min-w-0 items-baseline gap-2 border-l-2 pl-2 text-xs ${quoteAccentBorder} ${quoteBodyText}`}
      data-tree-quote=""
    >
      <span className="min-w-0 truncate">{on.quote}</span>
      {href === undefined ? null : (
        <a className="dispatch-inline-link shrink-0 text-page-muted underline" href={href}>
          {on.slug}
        </a>
      )}
    </span>
  );
}

export interface TreeRowProps {
  readonly depth: number;
  readonly row: Row;
  readonly issueKey: string;
  readonly selected: boolean;
  readonly folded: boolean;
  readonly tabStop: boolean;
  readonly mayWrite: boolean;
  readonly maySettle: boolean;
  readonly pending: boolean;
  readonly unsaved?: boolean;
  readonly note: string | undefined;
  readonly editing: boolean;
  readonly draft: string;
  readonly serves: readonly ServedRow[];
  readonly hands: RowHands;
  readonly near: NearCards;
  readonly position: number;
  readonly siblings: number;
  readonly parentNode: string | null;
  readonly here: PointMark | undefined;
  readonly answering: boolean;
  readonly asked: boolean;
  readonly menuOpen: boolean;
  readonly menuItems: readonly BulletItem[];
  readonly threadRead?: ThreadMark;
  /** Whether the reader gave this answer row's answer, so that its menu offers Take back. */
  readonly takesBack?: boolean;
}

export function rowDomId(id: string): string {
  return `tree-row-${id.replaceAll("/", "-")}`;
}

const GUIDES =
  "repeating-linear-gradient(to right, transparent 0 calc(var(--tree-step) / 2 - 1px), var(--color-page-guide) calc(var(--tree-step) / 2 - 1px) calc(var(--tree-step) / 2), transparent calc(var(--tree-step) / 2) var(--tree-step))";

export function depthStyle(depth: number): CSSProperties {
  const indent = `min(calc(var(--tree-step) * min(${depth}, var(--tree-cap))), 40%)`;
  return {
    backgroundImage: depth === 0 ? undefined : GUIDES,
    backgroundRepeat: "no-repeat",
    backgroundSize: `${indent} 100%`,
    paddingLeft: `calc(${indent} + 4px)`,
  };
}

function answerShift(depth: number): CSSProperties {
  return {
    "--tree-answer-shift": `calc(var(--tree-step) * (min(${depth + 1}, var(--tree-cap)) - min(${depth}, var(--tree-cap))))`,
  } as CSSProperties;
}

export const BULLET: Record<RowKind, string> = {
  answer: "rounded-full",
  check: "rotate-45 rounded-xs",
  constraint: "rounded-xs",
  post: "rounded-full",
  question: "rounded-full",
  requirement: "rounded-xs",
};

function bulletColour(row: Row): { fill: string; ring: string } {
  if (isRemoved(row.state)) return { fill: "bg-page-bullet", ring: "border-page-bullet" };
  switch (row.kind) {
    case "question":
      return { fill: "bg-page-question", ring: "border-page-question" };
    case "requirement":
      return { fill: "bg-page-statement", ring: "border-page-statement" };
    case "check":
      return { fill: "bg-page-check", ring: "border-page-check" };
    case "constraint":
      return { fill: "bg-page-step", ring: "border-page-step" };
    default:
      return row.person
        ? { fill: "bg-page-person", ring: "border-page-person" }
        : { fill: "bg-page-bullet", ring: "border-page-bullet" };
  }
}

export const SELECTED_FILL = "bg-page-selected";

export const READING_PAPER = "bg-page-paper";

export const ROW_SPACE =
  "[--tree-row-space:--spacing(2)] py-(--tree-row-space) md:[--tree-row-space:--spacing(1.5)]";

export const ROW_GRID =
  "grid grid-cols-[14px_20px_minmax(0,1fr)] gap-x-1 @min-[600px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_fit-content(40%)]";

function Field({
  name,
  children,
}: {
  readonly name: string;
  readonly children: ReactNode;
}): ReactNode {
  return (
    <div className="contents" data-tree-field={name}>
      <span className="flex items-start gap-2 py-1 text-xs whitespace-nowrap text-page-quiet">
        <span aria-hidden className="hidden h-4 shrink-0 items-center xl:flex">
          <span className="size-1 bg-page-bullet" />
        </span>
        {name}
      </span>
      <span className="min-w-0 py-1 text-xs text-page-muted">{children}</span>
    </div>
  );
}

const ACT_LOOK: Readonly<Record<RowAct, string>> = {
  accept: "border-page-statement text-page-statement",
  edit: "border-page-hair text-page-ink hover:border-page-quiet",
  reject: "border-page-hair text-page-failed hover:border-page-quiet",
};

function RowActs({
  id,
  mayWrite,
  pending,
  unsaved,
  hands,
}: {
  readonly id: string;
  readonly mayWrite: boolean;
  readonly pending: boolean;
  readonly unsaved: boolean;
  readonly hands: RowHands;
}): ReactNode {
  const shown = (["accept", "edit", "reject"] as const).filter((act) =>
    act === "edit" ? mayWrite : !unsaved
  );
  return (
    <span className="flex items-center gap-1" data-tree-acts="">
      {shown.map((act) => (
        // biome-ignore lint/plugin/native-control: the design Button takes no className, and the approved prototype draws each act with a hairline border in the act's own colour
        <button
          aria-busy={pending || undefined}
          aria-disabled={pending || undefined}
          className={`${ACT_BOX} cursor-pointer bg-page-paper aria-disabled:cursor-default aria-disabled:opacity-60 ${ACT_LOOK[act]}`}
          data-tree-act={act}
          key={act}
          onClick={() => {
            if (!pending) hands.act(id, act);
          }}
          tabIndex={-1}
          type="button"
        >
          {TREE_WORDS.acts[act]}
        </button>
      ))}
    </span>
  );
}

function CheckLines({
  row,
  serves,
}: {
  readonly row: Row;
  readonly serves: readonly ServedRow[];
}): ReactNode {
  const lines = checkFields(row.node.attributes);
  return (
    <>
      {serves.length === 0 ? null : (
        <Field name={fieldLabel("serves")}>
          {serves.map((served) => (
            <span className="block" key={served.id}>
              <a
                className="dispatch-inline-link text-page-muted underline decoration-page-hair"
                data-tree-select={served.id}
                href={`#${rowDomId(served.id)}`}
              >
                {served.words}
              </a>
            </span>
          ))}
        </Field>
      )}
      {lines.some((line) => line.name === "negative_control") ? null : (
        <Field name={TREE_WORDS.fields.failsWhen}>
          <span className="text-page-failed" data-tree-no-fails="">
            {TREE_WORDS.noFailsWhen}
          </span>
        </Field>
      )}
      {lines.map((line) => (
        <Field key={line.name} name={line.label}>
          <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{line.value}</span>
        </Field>
      ))}
    </>
  );
}

function RowTextarea({ value, ...props }: ComponentPropsWithRef<"textarea">): ReactNode {
  return (
    <InlineTextarea
      {...props}
      focusShownBy="container"
      label={TREE_WORDS.editLabel}
      value={typeof value === "string" ? value : ""}
    />
  );
}

function Editor({
  id,
  draft,
  hands,
  issueKey,
}: {
  readonly id: string;
  readonly draft: string;
  readonly hands: RowHands;
  readonly issueKey: string;
}): ReactNode {
  const box = useRef<MentionFieldHandle>(null);
  useLayoutEffect(() => {
    const element = box.current?.textarea();
    if (element == null) return;
    element.focus({ preventScroll: true });
    element.setSelectionRange(element.value.length, element.value.length);
  }, []);
  return (
    <span className="block text-page-ink forced-colors:outline-1 forced-colors:outline-solid">
      <MentionField
        body={draft}
        fieldRef={box}
        issueKey={issueKey}
        label={TREE_WORDS.editLabel}
        labelHidden
        listKeys={false}
        look=""
        onBlur={() => hands.leave(id)}
        onChange={(change) => hands.draft(id, change.body)}
        onDatePickerOpenChange={(open) => hands.holdDatePicker(id, open)}
        pickerFloats
        textarea={RowTextarea}
        textareaDataAttributes={{ "data-tree-editor": id }}
        writing={dispatchWritingBox("conversation-composer", "comment")}
      />
    </span>
  );
}

export function TreeRowMarkdown({
  row,
  issueKey,
}: {
  readonly row: Row;
  readonly issueKey: string;
}): ReactNode {
  const source =
    row.kind === "answer"
      ? undefined
      : textSourceOf(textSourceKind(row.node.kind), row.node.id, issueKey, null, row.by?.kind);
  return (
    <MarkdownBody markdown={row.text} source={source} taskComments={WHOLE_TEXT} tree={row.tree} />
  );
}

function Words({
  row,
  issueKey,
  near,
  onQuote,
  beside = false,
  ref,
}: {
  readonly row: Row;
  readonly issueKey: string;
  readonly near: boolean;
  readonly onQuote?: ((blocks: readonly string[]) => void) | undefined;
  readonly beside?: boolean;
  readonly ref?: Ref<HTMLDivElement> | undefined;
}): ReactNode {
  const quiet = isRemoved(row.state);
  const tone = quiet
    ? "text-page-quiet line-through decoration-page-quiet"
    : row.person
      ? "text-page-ink"
      : "text-page-words";
  if (row.text === "") return null;
  return (
    <QuotableText onQuote={onQuote}>
      <div
        ref={ref}
        className={`min-w-0 ${beside ? "[overflow-wrap:normal] [&_.dispatch-markdown]:[overflow-wrap:normal]" : "[overflow-wrap:anywhere]"} ${tone}`}
      >
        {near ? (
          <TreeRowMarkdown issueKey={issueKey} row={row} />
        ) : (
          <span className="whitespace-pre-wrap">{row.text}</span>
        )}
      </div>
    </QuotableText>
  );
}

function FoldMark({ folded }: { readonly folded: boolean }): ReactNode {
  return (
    <svg aria-hidden className={`size-2.5 ${folded ? "-rotate-90" : ""}`} viewBox="0 0 10 10">
      <path d="M2 3.5l3 3 3-3" fill="none" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

function removalOf(row: Row): { readonly by?: Actor; readonly at?: string } {
  switch (row.state) {
    case "rejected":
      return { at: row.node.rejected_at, by: row.node.rejected_by };
    case "withdrawn":
      return { at: row.node.withdrawn_at, by: row.node.withdrawn_by };
    case "deleted":
      return { at: row.node.deleted_at, by: row.node.deleted_by };
    default:
      return {};
  }
}

function Who({ actor }: { readonly actor: Actor }): ReactNode {
  return (
    <NodeActor
      actor={actor}
      className={actor.kind === "user" ? "font-semibold text-page-ink" : undefined}
    />
  );
}

interface Ending {
  readonly word: string;
  readonly by: Actor | undefined;
  readonly at: string | undefined;
}

function endingOf(row: Row): Ending | undefined {
  const closed = closedOf(row);
  if (closed !== undefined) {
    return { at: closed.at, by: closed.by, word: TREE_WORDS.closed[closedKind(closed.kind)] };
  }
  if (!isRemoved(row.state)) return undefined;
  const { at, by } = removalOf(row);
  return { at, by, word: stateWord(row.kind, row.state) };
}

function menuWords(row: Row): string {
  const state = stateWord(row.kind, row.state);
  const kind = TREE_WORDS.kinds[row.kind];
  return endingOf(row) !== undefined || state === "" ? kind : `${kind} · ${state}`;
}

function MenuHead({ row }: { readonly row: Row }): ReactNode {
  const ending = endingOf(row);
  return (
    <>
      {menuWords(row)}
      {row.by === undefined ? null : (
        <>
          {" · "}
          <Who actor={row.by} />
        </>
      )}
      {row.at === null ? null : (
        <>
          {" · "}
          <Timestamp at={row.at} />
        </>
      )}
      {ending === undefined ? null : (
        <span className="block" data-tree-menu-ending="">
          {ending.word}
          {ending.by === undefined ? null : (
            <>
              {` ${TREE_WORDS.by} `}
              <Who actor={ending.by} />
            </>
          )}
          {ending.at === undefined ? null : (
            <>
              {" · "}
              <Timestamp at={ending.at} />
            </>
          )}
        </span>
      )}
    </>
  );
}

function useAnswersTap(element: RefObject<HTMLElement | null>): void {
  useEffect(() => {
    const target = element.current;
    if (target === null) return undefined;
    const taken = () => {};
    target.addEventListener("click", taken);
    return () => target.removeEventListener("click", taken);
  }, [element]);
}

function TreeRowView({
  depth,
  menuOpen,
  menuItems,
  row,
  issueKey,
  selected,
  folded,
  tabStop,
  mayWrite,
  maySettle,
  pending,
  unsaved = false,
  note,
  editing,
  draft,
  serves,
  hands,
  near,
  position,
  siblings,
  parentNode,
  here,
  answering,
  asked,
  threadRead,
  takesBack = false,
}: TreeRowProps): ReactNode {
  const isNear = useCardNear(near, row.id, selected || editing);
  const words = useRef<HTMLDivElement>(null);
  useAnswersTap(words);
  const point = pointLook(here);
  const hasChildren = row.children.length > 0;
  const colour = bulletColour(row);
  const hollow = isProposalKind(row.kind) && row.state === "proposed";
  const waits = hollow && maySettle;
  const decided = row.kind === "question" && row.node.answer !== undefined;
  const closed = closedOf(row);
  const acts = waits ? (
    <RowActs hands={hands} id={row.id} mayWrite={mayWrite} pending={pending} unsaved={unsaved} />
  ) : undefined;
  const mayAnswer = !decided && !isRemoved(row.state) && mayWrite && !asked;
  const answerable = row.kind === "question" && closed === undefined && mayAnswer;
  const [actionsSlot, setActionsSlot] = useState<HTMLSpanElement | null>(null);
  const [choices, setChoices] = useState<HTMLDivElement | null>(null);
  const askId = row.node.id;
  const rooms = useContext(KeptRoomsOfView);
  useLayoutEffect(() => {
    if (actionsSlot === null || choices === null) return;
    return keepActionsRoom(rooms, askId, actionsSlot, choices);
  }, [actionsSlot, askId, choices, rooms]);
  const [questionWords, setQuestionWords] = useState<HTMLDivElement | null>(null);
  const quote =
    mayWrite && kindsUnder(row).length > 0
      ? (blocks: readonly string[]) => hands.quote(row.id, blocks)
      : undefined;
  const drawMenu = (takeBack?: MenuTakeBack): ReactNode =>
    menuOpen ? (
      <TreeBulletMenu
        items={
          takeBack?.held === true
            ? menuItems.map((item) => (item.act === "take-back" ? { ...item, held: true } : item))
            : menuItems
        }
        label={menuWords(row)}
        onAct={(act, press) => {
          if (act !== "take-back") {
            hands.menuAct(row.id, act);
            return;
          }
          if (takeBack === undefined || takeBack.held) return;
          takeBack.press(press);
          hands.closeMenu(row.id);
        }}
        onClose={() => hands.closeMenu(row.id)}
        row={row.id}
      >
        <MenuHead row={row} />
      </TreeBulletMenu>
    ) : null;
  const takesBackHere = takesBack && row.kind === "answer";
  const coldHistory =
    row.kind === "question" &&
    row.node.withdrawn_answer !== undefined &&
    !answerable &&
    !isRemoved(row.state);
  return (
    <div
      aria-expanded={hasChildren ? !folded : undefined}
      aria-level={depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`${ROW_GRID} rounded-md ${ROW_SPACE} pr-2 outline-none ${selected ? `${SELECTED_FILL} forced-colors:outline-2 forced-colors:-outline-offset-2 forced-colors:outline-solid` : ""}`}
      data-tree-kind={row.kind}
      data-tree-parent={parentNode ?? undefined}
      data-tree-state={row.state}
      id={rowDomId(row.id)}
      role="treeitem"
      style={depthStyle(depth)}
      tabIndex={tabStop ? 0 : -1}
      {...{ [ROW_ATTRIBUTE]: row.id }}
      {...point.row}
    >
      {hasChildren ? (
        // biome-ignore lint/plugin/native-control: the fold mark is an icon that takes no focus; the design Button takes only a string child
        <button
          aria-expanded={!folded}
          aria-label={folded ? TREE_WORDS.menu.unfold : TREE_WORDS.menu.fold}
          className="col-start-1 row-start-1 grid h-[22px] w-[14px] place-items-center text-page-quiet max-md:h-6"
          data-fold-mark={row.id}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={-1}
          type="button"
        >
          <FoldMark folded={folded} />
        </button>
      ) : (
        <span className="col-start-1 row-start-1" />
      )}
      <span className="relative col-start-2 row-start-1">
        {/* biome-ignore lint/plugin/native-control: the bullet is an icon that opens the row's menu; the design Button takes only a string child */}
        <button
          aria-haspopup="menu"
          aria-expanded={menuOpen}
          aria-label={TREE_WORDS.menu.label}
          className="grid h-[22px] w-5 place-items-center max-md:h-6"
          data-tree-bullet={row.id}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={-1}
          type="button"
        >
          <span
            className={`grid size-4 place-items-center rounded-full ${folded ? "bg-page-guide" : ""} ${point.ring}`}
            {...point.bullet}
          >
            <span
              className={`block size-[7px] ${decided ? "rotate-45 rounded-xs" : BULLET[row.kind]} ${hollow ? `border-2 ${colour.ring}` : colour.fill}`}
            />
          </span>
        </button>
        {takesBackHere ? null : drawMenu()}
      </span>
      <div
        // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css); a row's words are drawn at that size there too, so nothing moves when a line saves itself and the row takes its place
        className={`col-start-3 row-start-1 min-w-0 text-sm leading-prose max-xl:text-base max-xl:leading-6 max-xl:[&_.prose-sm]:text-base max-xl:[&_.prose-sm]:leading-6`}
        data-tree-words=""
        ref={words}
        {...(row.kind === "answer" ? keptRoomOf(rooms, askId) : undefined)}
      >
        {row.node.on === undefined ? null : <DocumentQuote on={row.node.on} />}
        {editing ? (
          <Editor draft={draft} hands={hands} id={row.id} issueKey={issueKey} />
        ) : row.kind === "answer" && answering ? (
          <TreeAnswer
            answering
            askId={row.node.id}
            change
            issueKey={issueKey}
            onClose={() => hands.stopAnswer(row.id)}
            onOpenedAgain={(focus) => hands.answerAgain(row.id, focus)}
          />
        ) : row.kind === "answer" ? (
          <div className="flow-root min-w-0" data-tree-answer-line="">
            {row.chosen.length > 0 ? (
              <span className="float-left mr-2 max-w-full font-semibold text-page-decision">
                {isNear ? <ChosenLabels row={row} /> : row.chosen.join(", ")}
              </span>
            ) : null}
            <Words
              beside={row.chosen.length > 0}
              issueKey={issueKey}
              near={isNear}
              onQuote={quote}
              row={row}
            />
          </div>
        ) : (
          <Words
            issueKey={issueKey}
            near={isNear}
            onQuote={quote}
            ref={row.kind === "question" ? setQuestionWords : undefined}
            row={row}
          />
        )}
      </div>
      {row.kind === "question" && closed === undefined ? (
        <div
          // biome-ignore lint/plugin/literal-style: the choices stand in the words' own size, as they did inside the words before the label took the corner, so a phone draws a field at 16 px and zooms nothing
          className="col-start-3 row-start-3 min-w-0 text-sm leading-prose max-xl:text-base max-xl:leading-6 max-xl:[&_.prose-sm]:text-base max-xl:[&_.prose-sm]:leading-6 @min-[600px]/tree:row-start-2"
          data-tree-choices=""
          ref={setChoices}
          style={mayAnswer ? answerShift(depth) : undefined}
        >
          {mayAnswer ? (
            <TreeAnswer
              actionsSlot={actionsSlot}
              questionWords={questionWords}
              answering={answering}
              askId={row.node.id}
              issueKey={issueKey}
              onClose={() => hands.stopAnswer(row.id)}
            />
          ) : (
            <TreeOptions answer={row.node.answer} askId={row.node.id} issueKey={issueKey} />
          )}
        </div>
      ) : null}
      <TreeRowLabel
        answering={answerable && answering}
        issueKey={issueKey}
        maySettle={maySettle}
        row={row}
      >
        {acts}
      </TreeRowLabel>
      <div
        className={`@container/fields col-start-1 -col-end-1 row-start-4 mt-1 min-w-0 has-[>:empty]:hidden @min-[300px]/tab:col-start-3 @min-[600px]/tree:row-start-3`}
        data-tree-fields=""
      >
        <div className="grid grid-cols-[max-content_minmax(0,1fr)] items-start gap-x-2 xl:grid-cols-[76px_minmax(0,1fr)]">
          {note === undefined ? null : (
            <span
              className="col-span-full min-w-0 py-1 text-xs font-semibold text-page-failed [overflow-wrap:anywhere]"
              data-tree-refusal=""
            >
              {note}
            </span>
          )}
          {row.kind !== "post" || row.node.failed_deliveries === undefined ? null : (
            <TreeMentionFailures
              attempts={row.node.failed_deliveries}
              issueKey={issueKey}
              row={row}
            />
          )}
          {closed === undefined || closed.reason.trim() === "" ? null : (
            <div
              className="col-span-full min-w-0 py-1 text-sm leading-prose text-page-words [overflow-wrap:anywhere]"
              data-tree-reason=""
            >
              {isNear ? (
                <MarkdownBody
                  markdown={closed.reason}
                  taskComments={WHOLE_TEXT}
                  tree={closed.reason_tree}
                />
              ) : (
                <span className="whitespace-pre-wrap">{closed.reason}</span>
              )}
            </div>
          )}
          {coldHistory ? <TreeTakenBackHistory askId={askId} /> : null}
          {takesBackHere ? (
            <TreeRowTakeBack
              askId={askId}
              holdsFocus={() =>
                document.getElementById(rowDomId(row.id))?.contains(document.activeElement) === true
              }
              issueKey={issueKey}
              menu={drawMenu}
              onTakenBack={(focus) => hands.answerAgain(row.id, focus)}
            />
          ) : null}
          {row.kind === "check" ? <CheckLines row={row} serves={serves} /> : null}
          <TreeDecided row={row} />
        </div>
      </div>
      <span className="sr-only" data-tree-note={row.id} role="status">
        {note}
      </span>
      {threadRead === undefined ? null : (
        <TreeThreadRead issueKey={issueKey} mark={threadRead} words={words} />
      )}
      {answerable ? (
        <span
          className={`relative col-start-1 -col-end-1 row-start-2 mt-3 flex h-0 w-0 items-center justify-end self-start justify-self-end @min-[300px]/tab:col-start-3 @min-[600px]/tree:col-start-4 @min-[600px]/tree:col-end-auto @min-[600px]/tree:mt-0 @min-[600px]/tree:items-end @min-[600px]/tree:self-end ${answering ? "" : "invisible"}`}
          ref={setActionsSlot}
          {...{ [ANSWER_ACTIONS]: row.node.id }}
        />
      ) : null}
    </div>
  );
}

export const TreeRowItem = memo(TreeRowView);
