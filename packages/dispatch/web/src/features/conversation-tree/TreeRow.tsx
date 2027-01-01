import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { InlineTextarea, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type ComponentPropsWithRef,
  type CSSProperties,
  memo,
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { issueAsksQuery } from "../../api/queries";
import type { Actor, Ask } from "../../api/types";
import { focusLost, focusNoScroll } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { type NearCards, useCardNear } from "../../lib/near-cards";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { MarkdownBody } from "../refs/MarkdownBody";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { QuotableText } from "../threads/SelectedWordsBar";
import {
  closedOf,
  isAskedBack,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  type TreeRow as Row,
  type RowKind,
} from "./assemble";
import { ChosenLabels } from "./ChosenLabels";
import { checkFields, fieldLabel } from "./check-fields";
import type { NodePlace, NodeResolution } from "./conversation-wire";
import { ROW_ATTRIBUTE } from "./row-name";
import { ANSWER_ACTIONS, TreeAnswer, TreeOptions } from "./TreeAnswer";
import { type BulletAct, type BulletItem, TreeBulletMenu } from "./TreeBulletMenu";
import { TreeMentionFailures } from "./TreeMentionFailures";
import { kindsUnder } from "./tree-lines";
import { NodeActor } from "./tree-names";
import { stateWord, TREE_WORDS } from "./tree-words";
import type { ActKind } from "./useNodeActs";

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
  readonly depth: number;
  readonly row: Row;
  readonly issueKey: string;
  readonly selected: boolean;
  readonly folded: boolean;
  readonly tabStop: boolean;
  readonly mayWrite: boolean;
  readonly maySettle: boolean;
  readonly pending: readonly ActKind[] | undefined;
  readonly unsaved?: boolean;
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

export const SELECTED_FILL = "bg-page-selected";

export const READING_PAPER = "bg-page-paper";

export const ROW_SPACE = "py-2 md:py-1.5";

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

const FIT_STEPS = ["dot", "tight", "kind"] as const;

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
  // biome-ignore lint/correctness/useExhaustiveDependencies: `drawn` is the trigger: each commit of other status words fits the line again, which the effect reads from the line itself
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

function narrowKind(row: Row): string | null {
  const decided = row.kind === "question" && row.node.answer !== undefined;
  return decided ? TREE_WORDS.decided : marginWord(row.kind);
}

function NarrowKind({
  row,
  fits = false,
  covered = false,
}: {
  readonly row: Row;
  readonly fits?: boolean;
  readonly covered?: boolean;
}): ReactNode {
  const decided = row.kind === "question" && row.node.answer !== undefined;
  const word = narrowKind(row);
  if (word === null) return null;
  return (
    <span
      aria-hidden
      className={`ml-auto shrink-0 pl-3 text-xs font-semibold @min-[600px]/tree:hidden ${covered ? "invisible" : ""} ${fits ? "group-data-[fit-kind]/fit:hidden" : ""} ${isRemoved(row.state) ? "text-page-quiet" : decided ? "text-page-decision" : MARGIN_COLOUR[row.kind]}`}
      data-tree-narrow-kind=""
    >
      {word}
    </span>
  );
}

function useAskedBack(issueKey: string, askId: string | undefined): boolean {
  const asked = useQuery({
    ...issueAsksQuery(issueKey),
    enabled: askId !== undefined,
    select: (asks: readonly Ask[]) => {
      const ask = askId === undefined ? undefined : asks.find((each) => each.id === askId);
      return ask !== undefined && isAskedBack(ask);
    },
  });
  return asked.data === true;
}

type UnderWords = "none" | "narrow" | "line";

/** A line under the words always when it holds a removal or a note; only in a narrow tree when it
 *  holds no more than an open question's state or the kind word, which a wide tree draws in its
 *  margin. */
function underWords(row: Row, note: string | undefined): UnderWords {
  if (row.state === "deleted" || note !== undefined) return "line";
  return isOpenQuestion(row) || narrowKind(row) !== null ? "narrow" : "none";
}

function UnderLine({
  issueKey,
  row,
  note,
  covered,
}: {
  readonly issueKey: string;
  readonly row: Row;
  readonly note: string | undefined;
  /** The Answer button stands over the end of the line, where the kind word stood. */
  readonly covered: boolean;
}): ReactNode {
  const line = useRef<HTMLSpanElement | null>(null);
  const open = isOpenQuestion(row);
  const askedBack = useAskedBack(issueKey, open ? row.node.id : undefined);
  const under = underWords(row, note);
  useFitSteps(line, `${row.state}|${note ?? ""}|${askedBack}|${under}`);
  const state =
    row.state === "deleted" ? (
      <RemovedLine row={row} />
    ) : open ? (
      <span
        className={askedBack ? undefined : "text-page-waiting-text"}
        data-tree-open-state={askedBack ? "asked-back" : "unanswered"}
      >
        {askedBack ? TREE_WORDS.askedBack : TREE_WORDS.unanswered}
      </span>
    ) : null;
  return (
    <>
      <span className="sr-only" data-tree-note={row.id} role="status">
        {note}
      </span>
      {under === "none" ? null : (
        <span
          className={`group/fit col-span-full flex min-w-0 py-1 text-xs text-page-muted ${under === "narrow" ? "@min-[600px]/tree:hidden" : ""}`}
          data-tree-field="under"
          ref={line}
        >
          {state === null ? null : (
            <span className={`min-w-0 whitespace-nowrap ${open ? "@min-[600px]/tree:hidden" : ""}`}>
              {state}
            </span>
          )}
          {note === undefined ? null : (
            <span
              className={`flex min-w-0 flex-1 ${state === null ? "" : open ? "pl-2 @min-[600px]/tree:pl-0" : "pl-2"}`}
            >
              <RefusalNote place="alone" words={note} />
            </span>
          )}
          <NarrowKind covered={covered} fits={row.state === "deleted"} row={row} />
        </span>
      )}
    </>
  );
}

/** A wide tree draws an open question's state in its margin, where it draws a decided one's. */
function OpenMargin({
  issueKey,
  row,
}: {
  readonly issueKey: string;
  readonly row: Row;
}): ReactNode {
  const askedBack = useAskedBack(issueKey, row.node.id);
  return (
    <span
      className={askedBack ? "text-page-muted" : "text-page-waiting-text"}
      data-tree-margin-state={askedBack ? "asked-back" : "unanswered"}
    >
      {askedBack ? TREE_WORDS.askedBack : TREE_WORDS.unanswered}
    </span>
  );
}

function closedWord(kind: string): string {
  return kind === "declined" || kind === "retracted"
    ? TREE_WORDS.closed[kind]
    : TREE_WORDS.closed.resolved;
}

function ClosedLine({ closed }: { readonly closed: NodeResolution }): ReactNode {
  return (
    <Field name={TREE_WORDS.fields.status} status>
      <span className="flex h-9 min-w-0 items-center md:h-7">
        <span
          className="shrink-0 whitespace-nowrap text-xs text-page-quiet"
          data-tree-closed={closed.kind}
        >
          {closedWord(closed.kind)}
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
  return (
    <span
      className="shrink-0 whitespace-nowrap text-xs text-page-quiet"
      data-tree-state={row.state}
    >
      {stateWord(row.kind, row.state)}
    </span>
  );
}

const ACT_LOOK: Readonly<Record<"accept" | "edit" | "reject", string>> = {
  accept: "border-page-statement text-page-statement",
  edit: "border-page-hair text-page-ink hover:border-page-quiet",
  reject: "border-page-hair text-page-failed hover:border-page-quiet",
};

function ActButton({
  act,
  busy = false,
  held,
  leaves,
  onPress,
  children,
}: {
  readonly act: keyof typeof ACT_LOOK;
  readonly busy?: boolean;
  readonly held: boolean;
  readonly leaves: RefObject<boolean>;
  readonly onPress: () => void;
  readonly children: string;
}): ReactNode {
  const own = useCallback(
    (button: HTMLButtonElement) => () => {
      if (document.activeElement === button) leaves.current = true;
    },
    [leaves]
  );
  return (
    // biome-ignore lint/plugin/native-control: the design Button takes no className, and the approved prototype draws each act with a hairline border in the act's own colour
    <button
      aria-busy={busy || undefined}
      // biome-ignore lint/plugin/literal-style: the approved prototype pads an act 1 px above and below and 9 px beside its words, 5 px beside when the status line is tight
      className={`shrink-0 cursor-pointer rounded-md border bg-page-paper px-[9px] py-px text-xs leading-5 font-medium whitespace-nowrap aria-disabled:cursor-default aria-disabled:opacity-60 group-data-[fit-tight]/fit:px-[5px] ${ACT_LOOK[act]}`}
      data-tree-act={act}
      onMouseDown={held ? (event) => event.preventDefault() : undefined}
      ref={own}
      tabIndex={-1}
      {...heldPress(held, onPress)}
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
  unsaved,
  note,
  hands,
}: {
  readonly row: Row;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly pending: readonly ActKind[] | undefined;
  readonly unsaved: boolean;
  readonly note: string | undefined;
  readonly hands: RowHands;
}): ReactNode {
  const waits = row.state === "proposed" && maySettle;
  const held = pending !== undefined;
  const accepting = pending?.includes("accept") === true;
  const line = useRef<HTMLSpanElement | null>(null);
  useFitSteps(line, `${row.state}|${waits}|${mayWrite}|${accepting}|${unsaved}|${note ?? ""}`);
  const leaves = useRef(false);
  useLayoutEffect(() => {
    if (!leaves.current) return;
    leaves.current = false;
    const own = line.current?.closest<HTMLElement>(`[${ROW_ATTRIBUTE}]`);
    if (own != null && focusLost()) focusNoScroll(own);
  });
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
            {unsaved ? null : (
              <ActButton
                act="accept"
                busy={accepting}
                held={held}
                leaves={leaves}
                onPress={() => hands.act(row.id, "accept")}
              >
                {accepting ? TREE_WORDS.accepting : TREE_WORDS.acts.accept}
              </ActButton>
            )}
            {mayWrite ? (
              <ActButton
                act="edit"
                held={held}
                leaves={leaves}
                onPress={() => hands.act(row.id, "edit")}
              >
                {TREE_WORDS.acts.edit}
              </ActButton>
            ) : null}
            {unsaved ? null : (
              <ActButton
                act="reject"
                held={held}
                leaves={leaves}
                onPress={() => hands.act(row.id, "reject")}
              >
                {TREE_WORDS.acts.reject}
              </ActButton>
            )}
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
        pickerFloats
        textarea={RowTextarea}
        textareaDataAttributes={{ "data-tree-editor": id }}
        writing={dispatchWritingBox("conversation-composer", "message-reply")}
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
    <MarkdownBody
      localizeAgentTimestamps={source?.kind === "comment" && source.authorKind === "session"}
      markdown={row.text}
      source={source}
      taskComments={WHOLE_TEXT}
      tree={row.tree}
    />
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

interface Ending {
  readonly word: string;
  readonly by: Actor | undefined;
  readonly at: string | undefined;
}

function endingOf(row: Row): Ending | undefined {
  const closed = closedOf(row);
  if (closed !== undefined) return { at: closed.at, by: closed.by, word: closedWord(closed.kind) };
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
  const decided = row.kind === "question" && row.node.answer !== undefined;
  const closed = closedOf(row);
  const under = underWords(row, note);
  const holdsFields =
    isProposalKind(row.kind) ||
    closed !== undefined ||
    (row.kind === "post" && row.node.failed_deliveries !== undefined) ||
    under === "line";
  const fieldsGap = holdsFields ? "mt-1" : under === "narrow" ? "mt-1 @min-[600px]/tree:mt-0" : "";
  const mayAnswer = !decided && !isRemoved(row.state) && mayWrite && !asked;
  const answerable = row.kind === "question" && closed === undefined && mayAnswer;
  const [actionsSlot, setActionsSlot] = useState<HTMLSpanElement | null>(null);
  const [questionWords, setQuestionWords] = useState<HTMLDivElement | null>(null);
  const quote =
    mayWrite && kindsUnder(row).length > 0
      ? (blocks: readonly string[]) => hands.quote(row.id, blocks)
      : undefined;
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
            items={menuItems}
            label={menuWords(row)}
            onAct={(act) => hands.menuAct(row.id, act)}
            onClose={() => hands.closeMenu(row.id)}
            row={row.id}
          >
            <MenuHead row={row} />
          </TreeBulletMenu>
        ) : null}
      </span>
      <div
        // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css); a row's words are drawn at that size there too, so nothing moves when a line saves itself and the row takes its place
        className={`col-start-3 row-start-1 min-w-0 text-sm leading-prose max-xl:text-base max-xl:leading-6 max-xl:[&_.prose-sm]:text-base max-xl:[&_.prose-sm]:leading-6`}
        data-tree-words=""
        ref={words}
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
        {row.kind === "question" && closed === undefined ? (
          mayAnswer ? (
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
          )
        ) : null}
      </div>
      <span
        className={`col-start-4 row-start-1 hidden min-w-0 truncate pl-3 text-xs leading-prose font-semibold @min-[600px]/tree:block ${isRemoved(row.state) ? "text-page-quiet" : decided ? "text-page-decision" : MARGIN_COLOUR[row.kind]}`}
        data-tree-margin=""
      >
        {decided ? (
          <span data-tree-decision="">{TREE_WORDS.decided}</span>
        ) : isOpenQuestion(row) ? (
          <OpenMargin issueKey={issueKey} row={row} />
        ) : (
          <span aria-hidden>{marginWord(row.kind)}</span>
        )}
      </span>
      <div
        className={`@container/fields col-start-1 -col-end-1 row-start-2 min-w-0 @min-[300px]/tab:col-start-3 ${fieldsGap}`}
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
              unsaved={unsaved}
            />
          ) : (
            <UnderLine
              covered={answerable && answering}
              issueKey={issueKey}
              note={note}
              row={row}
            />
          )}
          {row.kind !== "post" || row.node.failed_deliveries === undefined ? null : (
            <TreeMentionFailures
              attempts={row.node.failed_deliveries}
              issueKey={issueKey}
              row={row}
            />
          )}
          {closed === undefined ? null : <ClosedLine closed={closed} />}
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
          {row.kind === "check" ? <CheckLines row={row} serves={serves} /> : null}
        </div>
      </div>
      {answerable ? (
        // The Answer button's place: in a narrow tree at the end of the line under the words, where
        // the kind word stands; in a wide one in the margin, on the answer field's last line. Either
        // way the open question keeps no line of its own for it, so the question with its field is
        // as high as the question with its answer row under it once the answer is sent.
        <span
          className={`col-start-3 row-start-2 self-start justify-self-end @min-[600px]/tree:col-start-4 @min-[600px]/tree:row-start-1 @min-[600px]/tree:mb-1 @min-[600px]/tree:self-end @min-[600px]/tree:pl-3 ${answering ? "" : "invisible"}`}
          ref={setActionsSlot}
          {...{ [ANSWER_ACTIONS]: row.node.id }}
        />
      ) : null}
    </div>
  );
}

export const TreeRowItem = memo(TreeRowView);
