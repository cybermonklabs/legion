import type { StatusValue } from "@legion/design/forms";
import { Icon, Popover, PopoverClose, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { useCloseOnNavigation } from "../../hooks/useDialog";
import { PLAN_LOOKS, StateMark, SUBAGENT_LOOKS, SubagentList, TodoList } from "./ActivityLists";
import {
  type Activity,
  currentEntry,
  failedWords,
  hasPlan,
  hasSubagents,
  planCount,
  planTally,
  runningWords,
  subagentCountWords,
  tellingState,
  withEndedOf,
} from "./activity";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

const PALE = "text-text-disabled";

export const PillSheet = createContext<HTMLElement | null>(null);

interface PillWords {
  readonly count: string;
  readonly current?: string | undefined;
  readonly mark: StatusValue | "begun" | "turning";
  readonly state?: string | undefined;
  readonly unit?: string | undefined;
}

function todoMark(plan: NonNullable<Activity["plan"]>): PillWords["mark"] {
  const { done, total } = planCount(plan);
  if (total === 0) return PLAN_LOOKS.abandoned.mark;
  if (done === total) return PLAN_LOOKS.completed.mark;
  return done > 0 || currentEntry(plan)?.status === "in_progress"
    ? "begun"
    : PLAN_LOOKS.pending.mark;
}

function todoWords(plan: NonNullable<Activity["plan"]>): PillWords {
  return { ...planTally(plan), current: currentEntry(plan)?.content, mark: todoMark(plan) };
}

function subagentWords(frame: NonNullable<Activity["subagents"]>): PillWords {
  const state = tellingState(frame);
  return {
    count: subagentCountWords(frame),
    mark: state === "running" ? "turning" : SUBAGENT_LOOKS[state].mark,
    state: state === "failed" ? failedWords(frame) : runningWords(frame),
  };
}

const DRAWN_CHARS = 80;
const graphemes = new Intl.Segmenter();

export function firstWords(text: string): string {
  const characters = Array.from(graphemes.segment(text.trim()), ({ segment }) => segment);
  if (characters.length <= DRAWN_CHARS) return characters.join("");
  const head = characters.slice(0, DRAWN_CHARS + 1);
  const space = head.map((character) => /\s/u.test(character)).lastIndexOf(true);
  return `${head
    .slice(0, space > DRAWN_CHARS / 2 ? space : DRAWN_CHARS)
    .join("")
    .trimEnd()}…`;
}

function PillMark({ mark }: Pick<PillWords, "mark">): ReactNode {
  if (typeof mark !== "string") return <StateMark mark={mark} />;
  const turning = mark === "turning";
  return (
    <svg
      aria-hidden="true"
      className={`size-4 shrink-0 text-accent ${turning ? "animate-spin motion-reduce:animate-none" : ""}`}
      data-pill-mark={mark}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <circle cx="8" cy="8" r="5.5" strokeOpacity={turning ? 0.25 : 1} />
      {turning ? (
        <path d="M8 2.5A5.5 5.5 0 0 1 13.5 8" />
      ) : (
        <path d="M8 2.5a5.5 5.5 0 0 0 0 11Z" fill="currentColor" stroke="none" />
      )}
    </svg>
  );
}

const DOT = <span className={PALE}> · </span>;

interface PillState<Frame> {
  readonly leaves: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly onOpenChangeComplete: (open: boolean) => void;
  readonly open: boolean;
  readonly shown: Frame | undefined;
}

function useHeldFrame<Frame>(
  frame: Frame | undefined,
  paneShown: boolean,
  keep: (open: Frame, next: Frame) => Frame = (_open, next) => next
): PillState<Frame> {
  const [list, setList] = useState<"closed" | "closing" | "open">("closed");
  const [seen, setSeen] = useState({ frame, held: frame });
  const holds = list !== "closed";
  let held = holds ? seen.held : frame;
  if (holds && frame !== undefined && frame !== seen.frame) {
    held = held === undefined ? frame : keep(held, frame);
  }
  if (frame !== seen.frame || held !== seen.held) setSeen({ frame, held });
  return {
    leaves: paneShown || frame === undefined,
    onOpenChange: useCallback((open) => setList(open ? "open" : "closing"), []),
    onOpenChangeComplete: useCallback((open) => {
      if (!open) setList((now) => (now === "closing" ? "closed" : now));
    }, []),
    open: list === "open",
    shown: holds || !paneShown ? held : undefined,
  };
}

const SHEET_SHARE = 0.7;
const SHEET_STAYS = { align: "none", side: "none" } as const;
const POPOVER_STAYS_ABOVE = { align: "flip", fallbackAxisSide: "none", side: "none" } as const;

function useHeight(element: HTMLElement | null): number | undefined {
  const [height, setHeight] = useState<number>();
  useLayoutEffect(() => {
    if (element === null) return;
    const measure = () => setHeight(element.clientHeight);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [element]);
  return height;
}

function ActivityPill<Frame>({
  children,
  className,
  name,
  returnTo,
  state: { leaves, onOpenChange, onOpenChangeComplete, open },
  words: { count, current, mark, state: stateWords, unit },
}: {
  children: ReactNode;
  className?: string;
  name: string;
  returnTo: RefObject<HTMLElement | null>;
  state: PillState<Frame>;
  words: PillWords;
}): ReactNode {
  const popup = useRef<HTMLDivElement>(null);
  const sheet = useContext(PillSheet);
  const tall = useHeight(open ? sheet : null);
  const edge = useMemo(
    () =>
      sheet === null
        ? undefined
        : {
            contextElement: sheet,
            getBoundingClientRect: () => {
              const { bottom, left, width } = sheet.getBoundingClientRect();
              return new DOMRect(left, bottom, width, 0);
            },
          },
    [sheet]
  );
  useCloseOnNavigation(
    open,
    useCallback(() => onOpenChange(false), [onOpenChange])
  );
  const wasSheet = useRef(sheet !== null);
  useLayoutEffect(() => {
    const lost = document.activeElement === null || document.activeElement === document.body;
    if (open && wasSheet.current && sheet === null && lost) popup.current?.focus();
    wasSheet.current = sheet !== null;
  }, [open, sheet]);
  return (
    <Popover
      onOpenChange={onOpenChange}
      onOpenChangeComplete={onOpenChangeComplete}
      open={open}
      restoreFocusTo={() => (leaves ? returnTo.current : undefined)}
    >
      <PopoverTrigger className={className} shape="pill">
        <PillMark mark={mark} />
        <TruncatedText className="text-text-muted" title={current}>
          <b className="font-semibold tabular-nums text-text">{count}</b>
          {unit === undefined ? null : ` ${unit}`}
          {stateWords === undefined ? null : (
            <>
              {DOT}
              {stateWords}
            </>
          )}
          {current === undefined ? null : (
            <span className="@max-3xl/pills:hidden">
              {DOT}
              {firstWords(current)}
            </span>
          )}
        </TruncatedText>
        <span className={`flex ${open ? "text-accent" : PALE}`}>
          <Icon name={open ? "chevron-down" : "chevron-up"} />
        </span>
      </PopoverTrigger>
      <PopoverPopup
        align="start"
        anchor={edge}
        aria-label={name}
        className={
          sheet === null ? "w-80 p-3 font-normal" : "w-(--anchor-width) max-w-none! p-3 font-normal"
        }
        collisionAvoidance={sheet === null ? POPOVER_STAYS_ABOVE : SHEET_STAYS}
        data-sheet={sheet === null ? undefined : ""}
        initialFocus={popup}
        ref={popup}
        side="top"
        sideOffset={sheet === null ? undefined : 0}
        style={
          sheet === null || tall === undefined
            ? undefined
            : { maxHeight: `min(var(--available-height), ${Math.round(tall * SHEET_SHARE)}px)` }
        }
        tabIndex={0}
      >
        {sheet === null ? null : (
          <div className="sticky top-0 flex items-center justify-between gap-2 bg-surface pb-2">
            <span className="font-semibold">{name}</span>
            <PopoverClose aria-label={`Close ${name}`}>
              <Icon name="close" />
            </PopoverClose>
          </div>
        )}
        {children}
      </PopoverPopup>
    </Popover>
  );
}

export function ActivityPills({
  paneShown,
  plan,
  subagents,
}: Activity & { paneShown: boolean }): ReactNode {
  const place = useRef<HTMLDivElement>(null);
  const todo = useHeldFrame(hasPlan(plan) ? plan : undefined, paneShown);
  const helpers = useHeldFrame(
    hasSubagents(subagents) ? subagents : undefined,
    paneShown,
    withEndedOf
  );
  const drawn = todo.shown !== undefined || helpers.shown !== undefined;
  return (
    <div
      className={drawn ? `@container/pills mt-2 min-w-0 ${HIDDEN_WITH_KEYBOARD}` : ""}
      data-testid={drawn ? "agent-activity-pills" : undefined}
      ref={place}
      tabIndex={-1}
    >
      {drawn ? (
        <div className="flex flex-wrap items-center gap-x-1 gap-y-3 @3xl/pills:flex-nowrap @3xl/pills:gap-x-2">
          {todo.shown === undefined ? null : (
            <ActivityPill name="To-do" returnTo={place} state={todo} words={todoWords(todo.shown)}>
              <TodoList plan={todo.shown} />
            </ActivityPill>
          )}
          {helpers.shown === undefined ? null : (
            <ActivityPill
              className="@3xl/pills:shrink-0"
              name="Subagents"
              returnTo={place}
              state={helpers}
              words={subagentWords(helpers.shown)}
            >
              <SubagentList finishedShown frame={helpers.shown} />
            </ActivityPill>
          )}
        </div>
      ) : null}
    </div>
  );
}
