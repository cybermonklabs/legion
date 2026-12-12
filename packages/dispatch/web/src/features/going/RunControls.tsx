import {
  type CSSProperties,
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
} from "react";

import type { GoingRun } from "../../api/types";
import { DisplayMenu, type DisplayMenuProps } from "../../components/DisplayMenu";
import { pillClassName } from "../../components/Pill";
import { PinIcon } from "../../components/PinButton";
import {
  bgTransparent,
  focusWithinBorder,
  surfaceMutedHoverBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  inputClasses,
  pressedButtonAccent,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonCompact,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { conversationTitle, conversationWorking, setLevel, useGoingValue } from "./going-store";
import type { Asking } from "./useAsk";
import type { PlanAnswering } from "./usePlan";

/** The three modes, in the order the menu lists them, each with the one line on what it is for
 *  (design v3, state 12). R10's budgets are the server's: no model and no number shows here. */
const LEVELS: readonly {
  readonly label: string;
  readonly level: GoingRun["level"];
  readonly use: string;
}[] = [
  { label: "Fast", level: "fast", use: "quick lookups" },
  { label: "Standard", level: "standard", use: "most questions" },
  { label: "Deep", level: "deep", use: "big changes and reports; can take minutes" },
];

/** What the mode menu says on hover where it draws the mode's name: what a mode sets, and from
 *  when. */
const LEVEL_HINT = "How much work the next run may do. A change applies from the next message.";

/**
 * The mode menu (design v3, state 12): a trigger that names how much work the next run may do by
 * the mode that is on, "Standard", and the shared display menu of the three modes, each with one
 * line on what it is for (`DisplayMenu`), as the props of that menu. A change applies from the
 * next message, as the trigger's hover says where it draws the mode's name. The menu is one pick
 * that a choice ends (`closeOnChoice`): Enter, Space, Down and Up open it on the mode that is on,
 * and the arrows choose in it as in any radio group; a choice puts the cursor back in the box
 * (`focusConversationBox`), else leaves it on the trigger; Escape closes it and gives the focus
 * back to the trigger, and leaves the bar and the panel open. The menu stands over the page, so a
 * frame that cuts off what overflows it never cuts it. The bar hands these props to its control
 * bar's display slot, which draws the trigger at the bar's control height; the panel draws them
 * beside its box (`LevelControl`).
 */
export function useLevelMenu(): DisplayMenuProps {
  const chosen = useGoingValue((of) => of.level);
  const [open, setOpen] = useState(false);
  return {
    closeOnChoice: true,
    "data-testid": "going-level-button",
    focusAfterChoice: focusConversationBox,
    label: "Mode",
    onOpenChange: setOpen,
    open,
    openOnArrow: true,
    sections: [
      {
        id: "level",
        onChange: (value) => {
          const level = LEVELS.find((one) => one.level === value)?.level;
          if (level !== undefined) setLevel(level);
        },
        options: LEVELS.map(({ label, level, use }) => ({
          detail: `— ${use}`,
          label,
          value: level,
        })),
        value: chosen,
      },
    ],
    trigger: LEVELS.find((one) => one.level === chosen)?.label ?? chosen,
    triggerHint: LEVEL_HINT,
  };
}

/**
 * The panel's mode control (design v3, state 12): the mode menu (`useLevelMenu`) as a small text
 * button at the left of the panel's box, "Standard ▾". The menu stands clear of the whole row the
 * button is in, whose box is taller than the button, so it never covers a corner of the box
 * beside it.
 */
export function LevelControl(): ReactNode {
  const menu = useLevelMenu();
  const wrapper = useRef<HTMLDivElement>(null);
  return (
    <div className="shrink-0" data-testid="going-level" ref={wrapper}>
      <DisplayMenu
        {...menu}
        placeClearOf={() => wrapper.current?.parentElement ?? null}
        trigger={
          <>
            {menu.trigger} <span aria-hidden="true">▾</span>
          </>
        }
        // One width whatever the mode is named, so the box beside it never moves as the mode
        // changes (design v3, state 12), with the caret right after the label and the room left
        // after it, never across the button from a short label.
        triggerClassName={`inline-flex min-h-11 w-20 items-center justify-start gap-1 rounded-lg px-2 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 ${textSecondaryOnSurface} ${surfaceMutedHoverBg}`}
      />
    </div>
  );
}

/** A glyph of the page: its frame, and a filled block on it at `x` and `y`, `width` wide and
 *  `height` tall, where the conversation stands on the page. */
function PageGlyph({
  height,
  width,
  x,
  y,
}: {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}): ReactNode {
  return (
    <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
      <rect
        height="11"
        rx="1.5"
        stroke="currentColor"
        strokeWidth="1.25"
        width="13"
        x="1.5"
        y="2.5"
      />
      <rect fill="currentColor" height={height} rx="0.75" width={width} x={x} y={y} />
    </svg>
  );
}

/** The glyph of "Open over the page": the page, and the bar over it. */
function OverThePageIcon(): ReactNode {
  return <PageGlyph height={4} width={7} x={4.5} y={5} />;
}

/** An icon button of the header: the move and Close, the same bordered square in the bar and in
 *  the panel, as tall as History and New beside it. */
const HEADER_ICON_BUTTON = `flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border sm:min-h-7 sm:min-w-7 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

/** The button that moves the conversation, as an icon with its words as its tooltip: over the
 *  page a pin, "Keep at the side"; at the side the page with the bar over it, "Open over the
 *  page". The header draws it, and so does the bar's foot before Enter (design v3, state 1). */
export function MoveButton({
  move,
  onMove,
}: {
  readonly move: "Keep at the side" | "Open over the page";
  readonly onMove: () => void;
}): ReactNode {
  return (
    <button
      aria-label={move}
      className={HEADER_ICON_BUTTON}
      data-testid="going-move"
      onClick={onMove}
      title={move}
      type="button"
    >
      {move === "Open over the page" ? <OverThePageIcon /> : <PinIcon pinned={false} />}
    </button>
  );
}

/** The glyph of "Widen the panel": two arrows that point apart. */
function WidenIcon(): ReactNode {
  return (
    <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
      <path
        d="M9.5 2.5h4v4M13.5 2.5 9 7M6.5 13.5h-4v-4M2.5 13.5 7 9"
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

/** The glyph of "Dock at the side": the page, and a panel at its right. */
function DockIcon(): ReactNode {
  return <PageGlyph height={7} width={3} x={9.5} y={4.5} />;
}

/** How the panel at the side is sized, and the press that changes it: `wide` while it fills the
 *  app's content area, and `onToggle` widens it or docks it back to its side width. */
export interface PanelSize {
  readonly wide: boolean;
  readonly onToggle: () => void;
}

/** The button that widens the panel to the app's content area or docks it back, as an icon with
 *  its words as its tooltip and its name: "Widen the panel" while it is at the side width, "Dock
 *  at the side" while it is wide. It is one button in one place, so the focus stays on it as it
 *  changes. */
function SizeButton({ size }: { readonly size: PanelSize }): ReactNode {
  const words = size.wide ? "Dock at the side" : "Widen the panel";
  return (
    <button
      aria-label={words}
      className={HEADER_ICON_BUTTON}
      data-testid="going-size"
      onClick={size.onToggle}
      title={words}
      type="button"
    >
      {size.wide ? <DockIcon /> : <WidenIcon />}
    </button>
  );
}

/**
 * The header of the conversation, in the bar and in the panel (design v3, states 2 and 10), one
 * set in both: the conversation's title, its first question on one line, then History, a new
 * conversation, the button that moves it, and Close. The move and Close are icons with their
 * words as their tooltips, so the title keeps the room: over the page a pin, "Keep at the side";
 * at the side the page with the bar over it, "Open over the page"; and Close is × on both. The
 * panel at the side adds one more icon between the move and Close, which widens it to the app's
 * content area and docks it back (`size`, A6). While History shows (`history`), the header names
 * it, "History", with a back arrow that leaves it, and History is pressed. Each press is the
 * surface's own.
 */
export function ConversationHeader({
  history,
  move,
  onClose,
  onHistory,
  onMove,
  onNew,
  size,
}: {
  readonly history: boolean;
  readonly move: "Keep at the side" | "Open over the page";
  readonly onClose: () => void;
  readonly onHistory: () => void;
  readonly onMove: () => void;
  readonly onNew: () => void;
  /** The panel's width control; none where the surface has no width of its own, as the bar. */
  readonly size?: PanelSize;
}): ReactNode {
  const title = useGoingValue(conversationTitle);
  const open = useGoingValue((of) => of.conversation !== undefined || of.starting !== undefined);
  let named: ReactNode;
  if (history) {
    named = (
      <>
        <button
          aria-label="Back"
          className={HEADER_ICON_BUTTON}
          data-testid="going-history-back"
          onClick={onHistory}
          title="Back"
          type="button"
        >
          <span aria-hidden="true">‹</span>
        </button>
        <h2
          className={`min-w-0 flex-1 truncate text-sm font-medium ${textPrimaryOnSurface}`}
          data-testid="going-history-heading"
        >
          History
        </h2>
      </>
    );
  } else if (title === "") {
    named = <span className="flex-1" />;
  } else {
    named = (
      <h2
        className={`min-w-0 flex-1 truncate text-sm font-medium ${textPrimaryOnSurface}`}
        data-testid="going-title"
        title={title}
      >
        {title}
      </h2>
    );
  }
  return (
    <div
      className={`flex shrink-0 items-center gap-2 border-b px-3 py-1.5 ${borderDefault}`}
      data-testid="going-header"
    >
      {named}
      <button
        aria-pressed={history}
        className={`${secondaryButtonCompact} ${pressedButtonAccent}`}
        data-testid="going-history-button"
        onClick={onHistory}
        type="button"
      >
        History
      </button>
      {open ? (
        <button
          className={secondaryButtonCompact}
          data-testid="going-new"
          onClick={onNew}
          type="button"
        >
          New
        </button>
      ) : null}
      <MoveButton move={move} onMove={onMove} />
      {size === undefined ? null : <SizeButton size={size} />}
      <button
        aria-label="Close"
        className={HEADER_ICON_BUTTON}
        data-testid="going-close"
        onClick={onClose}
        title="Close"
        type="button"
      >
        <span aria-hidden="true">×</span>
      </button>
    </div>
  );
}

/** How the open conversation's newest run waits on its plan, as the box's words and its hint
 *  read it (`useAsk`). */
type PlanWaiting = Pick<Asking, "planWaits" | "runWaits"> & {
  readonly answering: Pick<PlanAnswering, "plan" | "unreadable">;
};

/** What the box says, and its hint says Enter does nothing for, while the run's record still says
 *  it waits on a plan whose read says Dispatch withdrew it. */
const WITHDREW_WORDS = "Dispatch withdrew this plan";

/** Whether the run's record still says it waits on its plan while the plan's read says Dispatch
 *  withdrew it: Enter then does nothing (`useAsk`). */
function waitsOnWithdrawn(asking: PlanWaiting): boolean {
  return asking.runWaits && asking.answering.plan?.withdrawn === true;
}

/**
 * What the conversation's box says it does now (design v2, rule 5): "Search or ask…" in the bar
 * before Enter ("Ask…" in the panel, which has no search), then "Ask a follow-up…", "Say what to
 * change…" while a plan waits, before its read and after a failed one too, "Dispatch withdrew
 * this plan" while the run's record still says it waits on a plan whose read says Dispatch
 * withdrew it, and "Answer…" once the agent asked the person a question (R8).
 */
export function boxWords({
  asked,
  asking,
  open,
  search,
}: {
  /** Whether the newest run's answer asks the person a question (`asksPerson`). */
  readonly asked: boolean;
  /** How the newest run waits on its plan, read or not yet read. */
  readonly asking: PlanWaiting;
  /** Whether a conversation is open, or its first run's start is out. */
  readonly open: boolean;
  /** Whether Enter in this box searches before a conversation is open: the bar's, not the
   *  panel's. */
  readonly search: boolean;
}): string {
  if (!open) return search ? "Search or ask…" : "Ask…";
  // Enter does nothing here: the run's record still says it waits, and its plan's read says
  // Dispatch withdrew it (`useAsk`).
  if (waitsOnWithdrawn(asking)) return WITHDREW_WORDS;
  if (asking.planWaits || asking.runWaits) return "Say what to change…";
  return asked ? "Answer…" : "Ask a follow-up…";
}

/** What Enter does where the box's words do not say it (design v2, Keys, "Bar, a plan waits"):
 *  while a plan waits, Enter in the empty box approves it, which the hint says so the card's
 *  Approve need not be in view, and with words in the box it sends them instead of approving;
 *  before the plan is read, Enter does nothing yet, and once its read failed the hint says why,
 *  as the card does above its Retry, rather than that the plan is still being read. While the
 *  run's record still says it waits on a plan whose read says Dispatch withdrew it, Enter does
 *  nothing and keeps the words in the box, and the hint says so. */
export function boxHint(asking: PlanWaiting, words: string): string | undefined {
  if (asking.planWaits) {
    return words.trim() === "" ? "↵ Approve" : "↵ sends your words instead of approving";
  }
  if (waitsOnWithdrawn(asking)) return `↵ does nothing: ${WITHDREW_WORDS}`;
  if (!asking.runWaits || asking.answering.plan !== undefined) {
    return undefined;
  }
  return asking.answering.unreadable?.message ?? "Reading the plan…";
}

/** The row of the conversation's box on the screen: the bar's or the panel's, one at a time. */
let shownBoxRow: HTMLElement | undefined;

/** Puts the cursor in the conversation's box on the screen ("Say what to do instead", design v2,
 *  state 7; a choice in the mode menu), and answers whether there was one. */
export function focusConversationBox(): boolean {
  const box = shownBoxRow?.querySelector<HTMLElement>("input, textarea");
  box?.focus();
  return box !== undefined && box !== null;
}

/** Makes the element `row` holds the row of the conversation's box on the screen while it is
 *  drawn, so `focusConversationBox` puts the cursor in the first box it holds: the panel's
 *  `BoxRow`, or the bar's strip, whose control bar holds the bar's box. */
export function useConversationBoxRow(row: RefObject<HTMLElement | null>): void {
  useEffect(() => {
    const shown = row.current ?? undefined;
    shownBoxRow = shown;
    return () => {
      if (shownBoxRow === shown) shownBoxRow = undefined;
    };
  }, [row]);
}

/** The padding and line of the box's input, which set the box's height inside its frame's border
 *  (`BoxFrame`), with the floor `styles.css` puts on every input below `xl`. */
const boxLineClassName = "py-2 text-sm";

/** The input the person types in, inside the box's frame (`BoxFrame`), which draws its border. */
export const boxInputClassName = `block min-w-0 flex-1 px-1.5 ${boxLineClassName} outline-none ${bgTransparent}`;

/**
 * The least width of the box's input, from what it says it does now (`placeholder`, `boxWords`):
 * room for those words whole - counted in the width of a digit (`ch`), which no letter of them
 * much outgrows - and the input's padding, so the 420 px panel never cuts "Ask a follow-up…" to
 * "Ask a follow-u". The context chip beside it gives way first (`BoxFrame`).
 */
export function boxInputStyle(placeholder: string): CSSProperties {
  return { minWidth: `calc(${[...placeholder].length}ch + 0.75rem)` };
}

/** The words a chip of a project says before its key, which a screen reader hears and the chip
 *  shows only in its tooltip. */
const PROJECT_WORDS = /^(the project )(\S+)$/u;

/**
 * The context chip (design v3, states 1, 2 and 10): what the next run acts on (`chip`), cut where
 * the chip ends, its whole words in its tooltip (`title`). A project's chip shows its key alone,
 * "OPS", as the design draws a chip, and keeps "the project OPS" for a screen reader and its
 * tooltip, so it stays whole beside Stop in the panel. The panel draws it in its box's frame
 * (`BoxFrame`), and the bar under its control bar, which holds controls alone.
 */
export function ContextChip({
  chip,
  title,
}: {
  readonly chip: string;
  readonly title: string | undefined;
}): ReactNode {
  const project = PROJECT_WORDS.exec(chip);
  return (
    <span
      // `shrink!` over the pill's own `shrink-0`: in a frame, the chip, not what the box says,
      // gives way.
      className={`${pillClassName("label")} max-w-48 min-w-0 shrink!`}
      data-testid="going-box-chip"
      title={title}
    >
      <span className="min-w-0 truncate">
        {project === null ? (
          chip
        ) : (
          <>
            <span className="sr-only">{project[1]}</span>
            {project[2]}
          </>
        )}
      </span>
    </span>
  );
}

/**
 * The panel's box (design v3, state 10): one frame holding the context chip on its left
 * (`ContextChip`, `chip` with its whole words in `chipTitle`), then `children`, the input. Where
 * the frame is narrow, the chip is cut before the input's words are (`boxInputStyle`).
 */
export function BoxFrame({
  children,
  chip,
  chipTitle,
}: {
  readonly children: ReactNode;
  readonly chip: string | undefined;
  readonly chipTitle: string | undefined;
}): ReactNode {
  return (
    <div
      className={`flex min-w-48 flex-1 items-center gap-1.5 rounded-lg border px-1.5 ${inputClasses(true)} ${focusWithinBorder}`}
    >
      {chip === undefined ? null : <ContextChip chip={chip} title={chipTitle} />}
      {children}
    </div>
  );
}

/** The stop square that Stop draws before its word: the panel's Stop and the bar's main action
 *  while the run works. */
export function StopSquare(): ReactNode {
  return <span aria-hidden="true" className="size-2.5 rounded-sm bg-current" />;
}

/**
 * The row of the panel's box (design v3, states 10 and 12): the mode control at its left, the box
 * itself (`box`, its `BoxFrame` with the context chip), and Stop at its right while the run works;
 * under it, the hint of what Enter does (`boxHint`). The box keeps its place among the row's parts
 * in every state, so the element the person types in, and its focus, stay as the row changes.
 * While the row is drawn, `focusConversationBox` puts the cursor in its box.
 */
export function BoxRow({
  box,
  hint,
  onStop,
}: {
  readonly box: ReactNode;
  readonly hint: string | undefined;
  readonly onStop: () => void;
}): ReactNode {
  const working = useGoingValue(conversationWorking);
  const row = useRef<HTMLDivElement>(null);
  useConversationBoxRow(row);
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-2" ref={row}>
        <LevelControl />
        {box}
        {working ? (
          // Stop is the one thing to press while the run works, so it is a filled button with
          // the stop square, not a quiet word beside the box.
          <button
            className={`inline-flex min-h-11 shrink-0 items-center gap-1.5 rounded-lg px-3 text-sm font-medium sm:min-h-9 ${primaryButtonBg} ${primaryButtonEnabledHoverBg}`}
            data-testid="going-stop"
            onClick={onStop}
            type="button"
          >
            <StopSquare />
            Stop
          </button>
        ) : null}
      </div>
      {hint === undefined ? null : (
        // The hint stands under the box, from the box's left edge (design v3, Keys: "the hint
        // under the box says so"), not under the mode button: it is indented by that
        // button's width (`w-20`, `LevelControl`) and the row's gap after it (`gap-2`). The
        // hint shows only while a plan waits, when no Stop stands in the row, so the row does
        // not wrap and the box stands where this indent says.
        <p className={`ps-22 text-xs ${textMutedOnSurface}`} data-testid="going-box-hint">
          {hint}
        </p>
      )}
    </div>
  );
}
