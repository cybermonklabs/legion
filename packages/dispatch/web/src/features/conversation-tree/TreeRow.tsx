import { InlineTextarea, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type CSSProperties,
  memo,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { issueAsksQuery } from "../../api/queries";
import type { Actor, Ask } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { type NearCards, useCardNear } from "../../lib/near-cards";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { QuotableText } from "../threads/SelectedWordsBar";
import {
  closedOf,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  type TreeRow as Row,
  type RowKind,
} from "./assemble";
import { checkFields, fieldLabel } from "./check-fields";
import type { NodePlace, NodeResolution } from "./conversation-wire";
import { TreeAnswer, TreeOptions } from "./TreeAnswer";
import { type BulletAct, type BulletItem, TreeBulletMenu } from "./TreeBulletMenu";
import { NodeActor } from "./tree-names";
import { stateWord, TREE_WORDS } from "./tree-words";

export type RowAct = "accept" | "edit" | "reject";

export interface RowHands {
  act(id: string, act: RowAct): void;
  quote(id: string, blocks: readonly string[]): void;
  menuAct(id: string, act: BulletAct): void;
  closeMenu(id: string): void;
  draft(id: string, text: string): void;
  leave(id: string): void;
  stopAnswer(id: string): void;
}

export const HERE_MARK = "shadow-[0_0_0_2px_var(--color-page-quiet)]";

export function marginWord(kind: RowKind): string | null {
  return kind === "post" || kind === "answer" ? null : TREE_WORDS.kinds[kind];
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
  /** How deep the tree draws this row now: its depth in the whole tree, or nearer the left while
      the reader is zoomed into one of its parents. */
  readonly depth: number;
  readonly row: Row;
  readonly issueKey: string;
  readonly selected: boolean;
  readonly folded: boolean;
  readonly tabStop: boolean;
  readonly mayWrite: boolean;
  readonly maySettle: boolean;
  readonly pending: boolean;
  readonly note: string | undefined;
  readonly editing: boolean;
  readonly draft: string;
  readonly serves: readonly ServedRow[];
  readonly hands: RowHands;
  readonly near: NearCards;
  readonly position: number;
  readonly siblings: number;
  readonly here: boolean;
  readonly parentNode: string | null;
  readonly answering: boolean;
  readonly asked: boolean;
  readonly menuOpen: boolean;
  readonly menuItems: readonly BulletItem[];
}

export const ROW_ATTRIBUTE = "data-tree-row";

export function rowDomId(id: string): string {
  return `tree-row-${id.replaceAll("/", "-")}`;
}

const GUIDES =
  "repeating-linear-gradient(to right, transparent 0 calc(var(--tree-step) / 2 - 1px), var(--color-page-guide) calc(var(--tree-step) / 2 - 1px) calc(var(--tree-step) / 2), transparent calc(var(--tree-step) / 2) var(--tree-step))";

/** The step a row takes in from its parent, and how far in it may stand at all: never past 40% of
    the row, so a chain of questions deep in the tree keeps its words readable where a shallow tree
    looks as it did. A row deeper than that stands at the edge, and a zoom draws it from its own
    root. */
export function depthStyle(depth: number): CSSProperties {
  const indent = `min(calc(var(--tree-step) * min(${depth}, var(--tree-cap))), 40%)`;
  return {
    backgroundImage: depth === 0 ? undefined : GUIDES,
    backgroundRepeat: "no-repeat",
    backgroundSize: `${indent} 100%`,
    paddingLeft: `calc(${indent} + 4px)`,
  };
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

export const MARGIN_COLOUR: Record<RowKind, string> = {
  answer: "text-page-quiet",
  check: "text-page-check",
  constraint: "text-page-step",
  post: "text-page-quiet",
  question: "text-page-question",
  requirement: "text-page-statement",
};

/** A row has no fill of its own: its kind shows in its bullet and its margin word, as in the
    approved outline mockup ("No borders, backgrounds, headers or footers"). Only the selected row,
    and the line being written, which is the selected row, carry a fill, and a quiet one with no
    ring, so nothing moves when a row is selected. */
export const SELECTED_FILL = "bg-page-selected";

/** The ground the rows are read on, the outline and its views alike: the page's paper, as in both
    approved mockups, so the selected row's quiet fill shows on it and every word keeps 4.5:1. */
export const READING_PAPER = "bg-page-paper";

/** A row's space above and below its words: the outliner mockup's 6 px from 48rem up, and 8 px on
    a narrower screen, where a row is a finger's target. */
export const ROW_SPACE = "py-2 md:py-1.5";

/** A field's name and its words. Whether the Status name shows, and how the names stand, follows
    the window's width, never a row's own width: a deeper row is narrower, and a name that came and
    went with the depth left the rows of one page unlike each other. From 80rem the names stand in
    a column of their own, each after a small square, as in the outliner mockup; below it the
    Status name is left out, as its words say what they are, and every other name stands on one
    line with its words after it. */
function Field({
  name,
  status = false,
  children,
}: {
  readonly name: string;
  readonly status?: boolean;
  readonly children: ReactNode;
}): ReactNode {
  return (
    <div className="group/fit contents" data-tree-field={name}>
      <span
        className={`gap-2 text-xs whitespace-nowrap text-page-quiet ${status ? "hidden h-9 items-center md:h-7 xl:flex" : "flex items-start py-1"}`}
      >
        <span aria-hidden className="hidden h-4 shrink-0 items-center xl:flex">
          <span className="size-1 bg-page-bullet" />
        </span>
        {name}
      </span>
      <span
        className={`min-w-0 text-xs text-page-muted ${status ? "@container/status col-span-full xl:col-span-1" : "py-1"}`}
      >
        {children}
      </span>
    </div>
  );
}

/** The steps a line takes to fit, in order. whom drops the person an agent writes for, which is
    the last part of the line that is not the name itself: a line that has dropped it still says
    who wrote the row, where who leaves no name at all. No step drops the Status name: it shows on
    every row of a window or on none (Field). */
const FIT_STEPS = ["dot", "tight", "kind", "when", "whom", "who"] as const;

/** Whether a line's parts pass its right edge, or a part that shrinks cuts its own words. A part
    that does not shrink is as wide as its words, so its scroll width says nothing of a cut: on a
    touch screen an act button's press area reaches past it and would read as one. */
function overflows(line: HTMLElement): boolean {
  const right = line.getBoundingClientRect().right;
  for (const child of line.children) {
    const style = getComputedStyle(child);
    if (style.display === "none") continue;
    if (child.getBoundingClientRect().right > right + 0.5) return true;
    const shrinks = style.flexShrink !== "0" && style.overflowX === "visible";
    if (shrinks && child.clientWidth > 0 && child.scrollWidth > child.clientWidth + 0.5) {
      return true;
    }
  }
  return false;
}

function useFitSteps(line: RefObject<HTMLElement | null>, drawn: string): void {
  useLayoutEffect(() => {
    const element = line.current;
    const holder = element?.closest<HTMLElement>("[data-tree-field]");
    const fields = element?.closest<HTMLElement>("[data-tree-fields]");
    if (element == null || holder == null || fields == null) return;
    const fit = () => {
      for (const step of FIT_STEPS) holder.removeAttribute(`data-fit-${step}`);
      for (const step of FIT_STEPS) {
        if (!overflows(element)) break;
        holder.setAttribute(`data-fit-${step}`, "");
      }
    };
    fit();
    let width = fields.getBoundingClientRect().width;
    const watch = new ResizeObserver(() => {
      const now = fields.getBoundingClientRect().width;
      if (Math.abs(now - width) < 0.5) return;
      width = now;
      fit();
    });
    watch.observe(fields);
    const words = new MutationObserver(fit);
    words.observe(element, { characterData: true, childList: true, subtree: true });
    return () => {
      watch.disconnect();
      words.disconnect();
    };
  }, [drawn, line]);
}

function Who({ actor }: { readonly actor: Actor }): ReactNode {
  return (
    <NodeActor
      actor={actor}
      className={actor.kind === "user" ? "font-semibold text-page-ink" : undefined}
    />
  );
}

function NarrowKind({
  row,
  fits = false,
}: {
  readonly row: Row;
  readonly fits?: boolean;
}): ReactNode {
  const decided = row.kind === "question" && row.node.answer !== undefined;
  const word = decided ? TREE_WORDS.decided : marginWord(row.kind);
  if (word === null) return null;
  return (
    <span
      aria-hidden
      className={`ml-auto shrink-0 pl-3 text-xs font-semibold @min-[600px]/tree:hidden ${fits ? "group-data-[fit-kind]/fit:hidden" : ""} ${isRemoved(row.state) ? "text-page-quiet" : decided ? "text-page-decision" : MARGIN_COLOUR[row.kind]}`}
      data-tree-narrow-kind=""
    >
      {word}
    </span>
  );
}

/** True while an open question waits on the agent: the person asked back, so the last word in its
 *  thread is the person's. Only the question's own row reads it, and only that answer re-draws it. */
function useAskedBack(issueKey: string, askId: string | undefined): boolean {
  const asked = useQuery({
    ...issueAsksQuery(issueKey),
    enabled: askId !== undefined,
    select: (asks: readonly Ask[]) => {
      const ask = askId === undefined ? undefined : asks.find((each) => each.id === askId);
      return ask?.state === "open" && ask.waiting_on !== undefined && ask.waiting_on !== "human";
    },
  });
  return asked.data === true;
}

function ByLine({
  issueKey,
  row,
  note,
}: {
  readonly issueKey: string;
  readonly row: Row;
  readonly note: string | undefined;
}): ReactNode {
  const line = useRef<HTMLSpanElement | null>(null);
  const open = isOpenQuestion(row);
  const askedBack = useAskedBack(issueKey, open ? row.node.id : undefined);
  useFitSteps(line, `${row.state}|${note ?? ""}|${askedBack}`);
  return (
    <span
      className="group/fit col-span-full flex min-w-0 py-1 text-xs text-page-muted"
      data-tree-field="by"
      ref={line}
    >
      <span className="min-w-0 whitespace-nowrap">
        {row.state === "deleted" ? (
          <RemovedLine row={row} />
        ) : (
          <>
            {row.by === undefined ? null : (
              <span className="group-data-[fit-who]/fit:sr-only">
                <Who actor={row.by} />
              </span>
            )}
            {row.at === null ? null : (
              <span className="group-data-[fit-when]/fit:sr-only">
                {row.by === undefined ? null : " · "}
                <Timestamp at={row.at} />
              </span>
            )}
          </>
        )}
        {open ? (
          /* While the person's word is the last in the thread the question waits on the agent, not
             on the reader: the by-line says so in the place of "unanswered", and the card draws no
             line of its own for it, so nothing in the row's height changes. */
          <span
            className={askedBack ? undefined : "text-page-waiting-text"}
            data-tree-open-state={askedBack ? "asked-back" : "unanswered"}
          >
            {row.by === undefined && row.at === null ? null : (
              <span className="group-data-[fit-who]/fit:hidden"> · </span>
            )}
            {askedBack ? TREE_WORDS.askedBack : TREE_WORDS.unanswered}
          </span>
        ) : null}
      </span>
      {note === undefined ? null : (
        <span className="flex min-w-0 flex-1 pl-2">
          <RefusalNote place="alone" words={note} />
        </span>
      )}
      <span className="sr-only" data-tree-note={row.id} role="status">
        {note}
      </span>
      <NarrowKind fits={row.state === "deleted"} row={row} />
    </span>
  );
}

function closedWord(kind: string): string {
  return kind === "declined" || kind === "retracted"
    ? TREE_WORDS.closed[kind]
    : TREE_WORDS.closed.resolved;
}

function ClosedLine({ closed }: { readonly closed: NodeResolution }): ReactNode {
  const line = useRef<HTMLSpanElement | null>(null);
  useFitSteps(line, `${closed.kind}|${closed.at}`);
  return (
    <Field name={TREE_WORDS.fields.status} status>
      <span
        className="flex h-9 min-w-0 flex-nowrap items-center whitespace-nowrap md:h-7"
        ref={line}
      >
        <span
          className="shrink-0 whitespace-nowrap text-xs text-page-quiet"
          data-tree-closed={closed.kind}
        >
          {closedWord(closed.kind)}
          <span className="group-data-[fit-who]/fit:sr-only">
            {` ${TREE_WORDS.by} `}
            <Who actor={closed.by} />
          </span>
          <span className="group-data-[fit-when]/fit:sr-only">
            {" · "}
            <Timestamp at={closed.at} />
          </span>
        </span>
      </span>
    </Field>
  );
}

type NotePlace = "slot" | "after" | "alone";

const NOTE_PLACE: Record<NotePlace, string> = {
  after: "hidden flex-1 truncate @min-[480px]/status:block",
  alone: "block flex-1 truncate",
  slot: "absolute inset-0 flex items-center @min-[480px]/status:hidden",
};

function RefusalNote({
  words,
  place,
}: {
  readonly words: string;
  readonly place: NotePlace;
}): ReactNode {
  return (
    <Popover>
      <PopoverTrigger
        aria-label={words}
        className={`min-w-0 cursor-pointer text-xs font-semibold text-page-failed ${NOTE_PLACE[place]}`}
        data-tree-refusal={place}
        nativeButton={false}
        render={<span />}
      >
        {place === "slot" ? (
          <>
            <span aria-hidden className="truncate group-data-[fit-dot]/fit:hidden">
              {words}
            </span>
            <span
              aria-hidden
              className="hidden size-2 rounded-full bg-page-failed group-data-[fit-dot]/fit:block"
            />
          </>
        ) : (
          words
        )}
      </PopoverTrigger>
      <PopoverPopup className="max-w-80 p-3 text-xs text-page-failed">{words}</PopoverPopup>
    </Popover>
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

function RemovedLine({ row }: { readonly row: Row }): ReactNode {
  const { state } = row;
  const { by, at } = removalOf(row);
  return (
    <span className="shrink-0 whitespace-nowrap text-xs text-page-quiet" data-tree-state={state}>
      {stateWord(row.kind, state)}
      {by === undefined ? null : (
        <>
          <span className="group-data-[fit-who]/fit:sr-only">
            {` ${TREE_WORDS.by} `}
            <Who actor={by} />
          </span>
          {at === undefined ? null : (
            <span className="group-data-[fit-when]/fit:sr-only">
              {" · "}
              <Timestamp at={at} />
            </span>
          )}
        </>
      )}
    </span>
  );
}

const ACT_LOOK: Readonly<Record<"accept" | "edit" | "reject", string>> = {
  accept: "border-page-statement text-page-statement",
  edit: "border-page-hair text-page-ink hover:border-page-quiet",
  reject: "border-page-hair text-page-failed hover:border-page-quiet",
};

/** An act on a proposal, as the approved prototype draws it: a hairline border, and Accept and
    Reject in their own colours. While the act is sent it says so and takes no second press. */
function ActButton({
  act,
  pending,
  onPress,
  children,
}: {
  readonly act: keyof typeof ACT_LOOK;
  readonly pending: boolean;
  readonly onPress: () => void;
  readonly children: string;
}): ReactNode {
  return (
    // biome-ignore lint/plugin/native-control: the design Button takes no className, and the approved prototype draws each act with a hairline border in the act's own colour
    <button
      aria-busy={pending || undefined}
      aria-disabled={pending || undefined}
      // biome-ignore lint/plugin/literal-style: the approved prototype pads an act 1 px above and below and 9 px beside its words, 5 px beside when the status line is tight
      className={`shrink-0 cursor-pointer rounded-md border bg-page-paper px-[9px] py-px text-xs leading-5 font-medium whitespace-nowrap aria-disabled:cursor-default aria-disabled:opacity-60 group-data-[fit-tight]/fit:px-[5px] ${ACT_LOOK[act]}`}
      data-tree-act={act}
      onClick={() => {
        if (!pending) onPress();
      }}
      tabIndex={-1}
      type="button"
    >
      {children}
    </button>
  );
}

function StatusLine({
  row,
  maySettle,
  mayWrite,
  pending,
  note,
  hands,
}: {
  readonly row: Row;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly pending: boolean;
  readonly note: string | undefined;
  readonly hands: RowHands;
}): ReactNode {
  const waits = row.state === "proposed" && maySettle;
  const line = useRef<HTMLSpanElement | null>(null);
  useFitSteps(line, `${row.state}|${waits}|${mayWrite}|${note ?? ""}`);
  return (
    <Field name={TREE_WORDS.fields.status} status>
      <span
        className="flex h-9 min-w-0 flex-nowrap items-center gap-2 whitespace-nowrap md:h-7 group-data-[fit-tight]/fit:gap-1"
        ref={line}
      >
        {waits ? (
          <span className="relative flex shrink-0 items-center">
            <span
              className={`rounded-md bg-page-waiting-tint px-2 text-xs font-semibold text-page-waiting-text group-data-[fit-dot]/fit:size-2 group-data-[fit-dot]/fit:rounded-full group-data-[fit-dot]/fit:bg-page-waiting group-data-[fit-dot]/fit:p-0 ${note === undefined ? "" : "@max-[479px]/status:invisible"}`}
              data-tree-state="proposed"
            >
              <span className="group-data-[fit-dot]/fit:sr-only">{TREE_WORDS.waits}</span>
            </span>
            {note === undefined ? null : <RefusalNote place="slot" words={note} />}
          </span>
        ) : isRemoved(row.state) ? (
          <RemovedLine row={row} />
        ) : (
          <span
            className={`shrink-0 text-xs ${row.state === "proposed" ? "font-semibold text-page-waiting-text" : "text-page-quiet"}`}
            data-tree-state={row.state}
          >
            {stateWord(row.kind, row.state)}
          </span>
        )}
        {waits ? (
          <span className="flex shrink-0 items-center gap-1 group-data-[fit-tight]/fit:gap-0">
            <ActButton act="accept" onPress={() => hands.act(row.id, "accept")} pending={pending}>
              {TREE_WORDS.acts.accept}
            </ActButton>
            {mayWrite ? (
              <ActButton act="edit" onPress={() => hands.act(row.id, "edit")} pending={pending}>
                {TREE_WORDS.acts.edit}
              </ActButton>
            ) : null}
            <ActButton act="reject" onPress={() => hands.act(row.id, "reject")} pending={pending}>
              {TREE_WORDS.acts.reject}
            </ActButton>
          </span>
        ) : null}
        {note === undefined ? null : <RefusalNote place={waits ? "after" : "alone"} words={note} />}
        <span className="sr-only" data-tree-note={row.id} role="status">
          {note}
        </span>
        <NarrowKind fits row={row} />
      </span>
    </Field>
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

function Editor({
  id,
  draft,
  hands,
}: {
  readonly id: string;
  readonly draft: string;
  readonly hands: RowHands;
}): ReactNode {
  const box = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    element.focus({ preventScroll: true });
    element.setSelectionRange(element.value.length, element.value.length);
  }, []);
  return (
    <span className="block text-page-ink forced-colors:outline-1 forced-colors:outline-solid">
      <InlineTextarea
        data-tree-editor={id}
        focusShownBy="container"
        label={TREE_WORDS.editLabel}
        onBlur={() => hands.leave(id)}
        onChange={(event) => hands.draft(id, event.target.value)}
        ref={box}
        value={draft}
      />
    </span>
  );
}

function Words({
  row,
  issueKey,
  near,
  onQuote,
  beside = false,
}: {
  readonly row: Row;
  readonly issueKey: string;
  readonly near: boolean;
  readonly onQuote?: ((blocks: readonly string[]) => void) | undefined;
  /** True where the words wrap beside the options an answer chose. There the line is a narrow
   *  strip, and a word the strip cannot hold must go below the options whole: both anywhere and
   *  break-word (the class the drawn markdown carries) draw it in two pieces there, so the words
   *  beside the options wrap as words, markdown and all. */
  readonly beside?: boolean;
}): ReactNode {
  const quiet = isRemoved(row.state);
  const tone = quiet
    ? "text-page-quiet line-through decoration-page-quiet"
    : row.person
      ? "text-page-ink"
      : "text-page-words";
  if (row.text === "") return null;
  const source =
    row.kind === "answer"
      ? undefined
      : textSourceOf(textSourceKind(row.node.kind), row.node.id, issueKey, null);
  return (
    <QuotableText onQuote={onQuote}>
      <div
        className={`min-w-0 ${beside ? "[overflow-wrap:normal] [&_.dispatch-markdown]:[overflow-wrap:normal]" : "[overflow-wrap:anywhere]"} ${tone}`}
      >
        {near ? (
          <MarkdownBody
            markdown={row.text}
            source={source}
            taskComments={WHOLE_TEXT}
            tree={row.tree}
          />
        ) : (
          <span className="whitespace-pre-wrap">{row.text}</span>
        )}
      </div>
    </QuotableText>
  );
}

/** The prototype's fold chevron, left of the bullet: the bullet itself opens the row's menu. */
function FoldMark({ folded }: { readonly folded: boolean }): ReactNode {
  return (
    <svg aria-hidden className={`size-2.5 ${folded ? "-rotate-90" : ""}`} viewBox="0 0 10 10">
      <path d="M2 3.5l3 3 3-3" fill="none" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

function menuHead(row: Row): string {
  const state = stateWord(row.kind, row.state);
  const kind = TREE_WORDS.kinds[row.kind];
  return state === "" ? kind : `${kind} · ${state}`;
}

/** A finger's tap on a row's words goes to the row, never to a button near them: a browser moves
    a tap onto the nearest element that answers a press, so the words answer one themselves. */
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
  note,
  editing,
  draft,
  serves,
  hands,
  near,
  position,
  siblings,
  here,
  parentNode,
  answering,
  asked,
}: TreeRowProps): ReactNode {
  const isNear = useCardNear(near, row.id, selected || editing);
  const words = useRef<HTMLDivElement>(null);
  useAnswersTap(words);
  const hasChildren = row.children.length > 0;
  const colour = bulletColour(row);
  const hollow = isProposalKind(row.kind) && row.state === "proposed";
  const personLine = (row.kind === "answer" || row.kind === "post") && row.person;
  const decided = row.kind === "question" && row.node.answer !== undefined;
  const closed = closedOf(row);
  const mayAnswer = !decided && !isRemoved(row.state) && mayWrite && !asked;
  const quote = mayWrite ? (blocks: readonly string[]) => hands.quote(row.id, blocks) : undefined;
  return (
    <div
      aria-expanded={hasChildren ? !folded : undefined}
      aria-level={depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`grid grid-cols-[14px_20px_minmax(0,1fr)] gap-x-1 rounded-md ${ROW_SPACE} pr-2 outline-none @min-[600px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_7rem] @min-[900px]/tree:grid-cols-[14px_20px_minmax(0,1fr)_9rem] ${selected ? `${SELECTED_FILL} forced-colors:outline-2 forced-colors:-outline-offset-2 forced-colors:outline-solid` : ""}`}
      data-tree-kind={row.kind}
      data-tree-parent={parentNode ?? undefined}
      data-tree-state={row.state}
      id={rowDomId(row.id)}
      role="treeitem"
      style={depthStyle(depth)}
      tabIndex={tabStop ? 0 : -1}
      {...{ [ROW_ATTRIBUTE]: row.id }}
      {...(here ? { "data-tree-here": "" } : {})}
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
            className={`grid size-4 place-items-center rounded-full ${folded ? "bg-page-guide" : ""} ${here ? HERE_MARK : ""}`}
            {...(here ? { "data-tree-here-mark": "" } : {})}
          >
            <span
              className={`block size-[7px] ${decided ? "rotate-45 rounded-xs" : BULLET[row.kind]} ${hollow ? `border-2 ${colour.ring}` : colour.fill}`}
            />
          </span>
        </button>
        {menuOpen ? (
          <TreeBulletMenu
            head={menuHead(row)}
            items={menuItems}
            onAct={(act) => hands.menuAct(row.id, act)}
            onClose={() => hands.closeMenu(row.id)}
            row={row.id}
          />
        ) : null}
      </span>
      <div
        // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css); a row's words are drawn at that size there too, so nothing moves when a line saves itself and the row takes its place
        className={`col-start-3 row-start-1 min-w-0 text-sm leading-prose max-xl:text-base max-xl:leading-6 max-xl:[&_.prose-sm]:text-base max-xl:[&_.prose-sm]:leading-6 ${personLine ? "border-l-2 border-page-person pl-2.5" : ""}`}
        data-tree-words=""
        ref={words}
      >
        {row.node.on === undefined ? null : <DocumentQuote on={row.node.on} />}
        {editing ? (
          <Editor draft={draft} hands={hands} id={row.id} />
        ) : row.kind === "answer" && answering ? (
          <TreeAnswer
            answering
            askId={row.node.id}
            change
            issueKey={issueKey}
            onClose={() => hands.stopAnswer(row.id)}
          />
        ) : row.kind === "answer" ? (
          <div className="flow-root min-w-0" data-tree-answer-line="">
            {row.chosen.length > 0 ? (
              <span className="float-left mr-2 max-w-full font-semibold text-page-decision">
                {row.chosen.join(", ")}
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
          <Words issueKey={issueKey} near={isNear} onQuote={quote} row={row} />
        )}
        {row.kind === "question" && closed === undefined ? (
          mayAnswer ? (
            <TreeAnswer
              answering={answering}
              askId={row.node.id}
              issueKey={issueKey}
              onClose={() => hands.stopAnswer(row.id)}
            />
          ) : (
            <TreeOptions answer={row.node.answer} askId={row.node.id} issueKey={issueKey} />
          )
        ) : null}
      </div>
      <span
        className={`col-start-4 row-start-1 hidden min-w-0 truncate pl-3 text-xs leading-prose font-semibold @min-[600px]/tree:block ${isRemoved(row.state) ? "text-page-quiet" : decided ? "text-page-decision" : MARGIN_COLOUR[row.kind]}`}
        data-tree-margin=""
      >
        {decided ? (
          <span data-tree-decision="">{TREE_WORDS.decided}</span>
        ) : (
          <span aria-hidden>{marginWord(row.kind)}</span>
        )}
      </span>
      <div
        className={`@container/fields col-start-1 -col-end-1 row-start-2 mt-1 min-w-0 @min-[300px]/tab:col-start-3 ${personLine ? "pl-3" : ""}`}
        data-tree-fields=""
      >
        <div className="grid grid-cols-[max-content_minmax(0,1fr)] items-start gap-x-2 xl:grid-cols-[76px_minmax(0,1fr)]">
          {isProposalKind(row.kind) ? (
            <StatusLine
              hands={hands}
              maySettle={maySettle}
              mayWrite={mayWrite}
              note={note}
              pending={pending}
              row={row}
            />
          ) : (
            <ByLine issueKey={issueKey} note={note} row={row} />
          )}
          {closed === undefined ? null : <ClosedLine closed={closed} />}
          {closed === undefined || closed.reason.trim() === "" ? null : (
            <div
              className="col-span-full min-w-0 py-1 text-sm leading-prose text-page-words [overflow-wrap:anywhere]"
              data-tree-reason=""
            >
              {isNear ? (
                <MarkdownBody markdown={closed.reason} taskComments={WHOLE_TEXT} />
              ) : (
                <span className="whitespace-pre-wrap">{closed.reason}</span>
              )}
            </div>
          )}
          {row.kind === "check" ? <CheckLines row={row} serves={serves} /> : null}
        </div>
      </div>
    </div>
  );
}

export const TreeRowItem = memo(TreeRowView);
