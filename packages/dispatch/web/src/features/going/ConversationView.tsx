import { type ReactNode, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { CopyButton } from "../../components/CopyButton";
import { primaryButton, scrollFadeTop, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButton,
  secondaryButtonCompact,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { moveTheBox } from "../doc/readers-place";
import { timeWords } from "../refs/dispatch-time";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { AnswerBlock } from "../search/blocks/AnswerBlock";
import type { GoingLevel, GoingRun } from "./going-run";
import {
  dropQueued,
  endReason,
  newConversation,
  type GoingState,
  type RunEntry,
  runWithdrawal,
  shownState,
  useGoing,
  useGoingValue,
} from "./going-store";
import { cutsReply, type EndWords, endWords, WITHDRAWN_WORDS } from "./run-states";
import { foldWords, RunTimer, StepSection } from "./step-section/StepSection";
import { useWaitWords } from "./useWaitWords";

const FOOT_SLACK = 24;
// Smooth scrolling can keep moving after the person's last input.
const INPUT_COUNTS_MS = 1_000;

function Thinking({ since }: { readonly since: number }): ReactNode {
  return (
    <p className={`text-[13px] ${textSecondaryOnSurface}`} data-testid="going-thinking">
      <span role="status">Thinking…</span>{" "}
      <RunTimer className={textMutedOnSurface} since={since} testId="going-thinking-timer" />
    </p>
  );
}

function Words({
  queued = false,
  testId = "going-run-words",
  words,
}: {
  readonly queued?: boolean;
  readonly testId?: string;
  readonly words: string;
}): ReactNode {
  const look = queued
    ? `border border-dashed ${borderStrong} ${textSecondaryOnSurface}`
    : `${surfaceMutedBg} ${textPrimaryOnSurface}`;
  return (
    <p
      className={`w-fit max-w-full rounded-lg px-3 py-2 text-sm break-words whitespace-pre-wrap ${look}`}
      data-queued={queued ? "true" : undefined}
      data-testid={testId}
    >
      {words}
    </p>
  );
}

function workedMs(run: RunEntry): number | undefined {
  const { record } = run;
  const recordEnded = record.state !== "queued" && record.state !== "working";
  if (recordEnded && record.used.working_ms > 0) return record.used.working_ms;
  return run.settledAt !== undefined && (!recordEnded || run.startedHere)
    ? run.settledAt - run.since
    : undefined;
}

// A saved block cannot have been drawn after the turn finished, even if read back later.
function blockTime(read: number | undefined, record: GoingRun): number | undefined {
  const finished = record.finished_at === null ? undefined : Date.parse(record.finished_at);
  if (read === undefined || finished === undefined) return read ?? finished;
  return Math.min(read, finished);
}

function AnswerFoot({
  answer,
  onRetry,
  status,
}: {
  readonly answer: string;
  readonly onRetry: () => void;
  readonly status: string;
}): ReactNode {
  return (
    <div className="group flex flex-wrap items-center gap-1" data-testid="going-run-foot">
      <p className={`text-xs ${textMutedOnSurface}`} data-testid="going-run-state" role="status">
        {status}
      </p>
      <div className="flex items-center opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100">
        <CopyButton label="Copy the answer" value={timeWords(answer)} what="answer" />
        <button
          className={`inline-flex min-h-11 items-center rounded-lg px-2 text-xs md:min-h-8 ${linkText} ${linkHoverText}`}
          data-testid="going-run-retry"
          onClick={onRetry}
          type="button"
        >
          Retry
        </button>
      </div>
    </div>
  );
}

/** Stops and failures keep the partial result above one sentence and its next action. */
function RunEnd({
  bound,
  newest,
  onContinue,
  onRetry,
  words,
}: {
  readonly bound: boolean;
  readonly newest: boolean;
  readonly onContinue: (level?: GoingLevel) => void;
  readonly onRetry: () => void;
  readonly words: EndWords;
}): ReactNode {
  const starting = useGoingValue((of) => of.starting !== undefined);
  if (words.noModel) {
    return (
      <p
        className={`text-sm ${textSecondaryOnSurface}`}
        data-testid="going-cannot-answer"
        role="status"
      >
        {words.text}
      </p>
    );
  }
  const action = words.action;
  let next: ReactNode = null;
  if (newest && action === "continue") {
    next = (
      <>
        <button
          className={primaryButton}
          data-testid="going-run-continue"
          disabled={starting}
          onClick={() => onContinue()}
          type="button"
        >
          Continue
          <span aria-hidden="true" className="ml-2 font-normal">
            ↵
          </span>
        </button>
        {words.continueInDeep ? (
          <button
            className={secondaryButton}
            disabled={starting}
            onClick={() => onContinue("deep")}
            type="button"
          >
            Continue in Deep
          </button>
        ) : null}
      </>
    );
  } else if (newest && action !== undefined) {
    next = (
      <button
        className={primaryButton}
        data-testid="going-run-action"
        disabled={starting}
        onClick={action === "new" ? newConversation : onRetry}
        type="button"
      >
        {action === "new" ? (
          "Start a new conversation"
        ) : (
          <>
            Try again
            <span aria-hidden="true" className="ml-2 font-normal">
              ↵
            </span>
          </>
        )}
      </button>
    );
  }
  return (
    <div
      className={`space-y-2 rounded-lg border p-3 ${borderDefault} ${surfaceMutedBg}`}
      data-action={action}
      data-testid={bound ? "going-run-bound" : "going-run-end"}
    >
      <p className={`text-sm ${textSecondaryOnSurface}`} data-testid="going-run-state" role="status">
        {words.text}
      </p>
      {next === null ? null : <div className="flex flex-wrap items-center gap-2">{next}</div>}
    </div>
  );
}

interface WholeBlock {
  readonly run: string;
  readonly block: number;
}

interface ConversationActions {
  readonly onContinue: (run: string, level?: GoingLevel) => void;
  readonly onRetry: (words: string) => void;
}

function RunTurn({
  newest,
  onContinue,
  onRetry,
  onShowAll,
  run,
}: ConversationActions & {
  readonly newest: boolean;
  readonly onShowAll: (whole: WholeBlock) => void;
  readonly run: RunEntry;
}): ReactNode {
  const { frames, record } = run;
  const state = shownState(run);
  const working = state === "working";
  const waitLine = useWaitWords(working ? frames.waitingUntil : undefined);
  const withdrawal = runWithdrawal(run);
  if (withdrawal !== undefined) {
    return (
      <li className="space-y-2" data-run={run.id} data-state={state} data-testid="going-run">
        <Words words={record.words} />
        <p
          className={`text-sm ${textSecondaryOnSurface}`}
          data-testid="going-run-withdrawn"
          role="status"
        >
          {WITHDRAWN_WORDS[withdrawal]}
        </p>
      </li>
    );
  }

  const steps = frames.steps.filter((step) => step.label !== "" && step.kind !== "write");
  const answer = frames.replies.at(-1);
  const thinking =
    working && steps.length === 0 && answer === undefined && frames.blocks.length === 0;
  const reason = endReason(run);
  const stopped = state === "stopped_bound" || state === "stopped_person";
  const ended =
    stopped || state === "failed"
      ? endWords(state, reason, record.level, foldWords(steps))
      : undefined;
  const cut = answer !== undefined && frames.answerLast && cutsReply(reason);
  const status = frames.waitsForPerson ? "Waits for your answer" : "Done";
  return (
    <li className="space-y-2" data-run={run.id} data-state={state} data-testid="going-run">
      <Words words={record.words} />
      {thinking ? <Thinking since={run.since} /> : null}
      <StepSection
        folded={!working}
        live={working}
        since={run.since}
        steps={steps}
        workedMs={workedMs(run)}
      />
      {waitLine === undefined ? null : (
        <p
          className={`text-[13px] ${textSecondaryOnSurface}`}
          data-testid="going-run-wait"
          role="status"
        >
          {waitLine}
        </p>
      )}
      {run.reconnecting ? (
        <p
          className={`text-xs ${textMutedOnSurface}`}
          data-testid="going-run-reconnecting"
          role="status"
        >
          Reconnecting…
        </p>
      ) : null}
      {answer === undefined ? null : (
        <div
          className={`text-sm ${textPrimaryOnSurface} [&_li[data-chip-leads]]:list-none`}
          data-cut={cut ? "true" : undefined}
          data-testid="going-run-answer"
        >
          <MarkdownBody
            chips
            markdown={cut ? `${answer.trimEnd()}…` : answer}
            referenceText=""
            softBreaks="line"
            surface="agent-turn-text"
            taskComments={WHOLE_TEXT}
          />
        </div>
      )}
      {frames.withheld > 0 ? (
        <p className={`text-xs ${textSecondaryOnSurface}`} data-testid="going-run-withheld">
          {frames.withheld === 1
            ? "The model's content filter held back one result, so this answer may miss it."
            : `The model's content filter held back ${frames.withheld} results, so this answer may miss them.`}
        </p>
      ) : null}
      {frames.blocks.map((block, index) => (
        <AnswerBlock
          asOf={blockTime(run.blocksAt[index], record)}
          block={block}
          // biome-ignore lint/suspicious/noArrayIndexKey: a saved block has no ID and is only appended
          key={index}
          onShowAll={() => onShowAll({ block: index, run: run.id })}
        />
      ))}
      {ended !== undefined ? (
        <RunEnd
          bound={state === "stopped_bound"}
          newest={newest}
          onContinue={(level) => onContinue(run.id, level)}
          onRetry={() => onRetry(record.words)}
          words={ended}
        />
      ) : state === "done" && answer !== undefined ? (
        <AnswerFoot answer={answer} onRetry={() => onRetry(record.words)} status={status} />
      ) : state === "waiting" || state === "done" ? (
        <p className={`text-xs ${textMutedOnSurface}`} data-testid="going-run-state" role="status">
          {state === "waiting" ? "Waiting for approval" : status}
        </p>
      ) : null}
      {run.unreadable === undefined ? null : (
        <p className={`text-xs ${dangerText}`} role="alert">
          {run.unreadable}
        </p>
      )}
    </li>
  );
}

function QueuedTurn({ queued }: { readonly queued: NonNullable<GoingState["queued"]> }): ReactNode {
  return (
    <div className="mt-4 space-y-1" data-testid="going-queued">
      <Words queued testId="going-queued-words" words={queued.words} />
      <p className={`flex items-center gap-1 text-xs ${textMutedOnSurface}`}>
        Sends when this run ends
        <button
          aria-label="Drop these words"
          className="rounded px-1 hover:underline"
          onClick={() => dropQueued(queued)}
          type="button"
        >
          ×
        </button>
      </p>
    </div>
  );
}

/** Follow the newest output until the person scrolls away. Browser-generated scrolls, including
 * our own, do not give up following. A different conversation starts at its foot. */
function useFollow(
  runs: readonly RunEntry[],
  starting: GoingState["starting"],
  queued: GoingState["queued"]
) {
  const conversation = runs[0]?.record.conversation;
  const output = useRef<{
    readonly queued: GoingState["queued"];
    readonly runs: readonly RunEntry[];
    readonly starting: GoingState["starting"];
  }>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const following = useRef(true);
  const followed = useRef(conversation);
  const acted = useRef(Number.NEGATIVE_INFINITY);
  const held = useRef(false);
  const kept = useRef(Number.NaN);
  const [behind, setBehind] = useState(false);
  const [cut, setCut] = useState(false);
  const keep = useCallback((element: HTMLElement) => {
    moveTheBox(element, element.scrollHeight - element.scrollTop);
    kept.current = element.scrollTop;
    setCut(element.scrollTop > 0);
  }, []);
  // Compare visible turns by identity; changes to other conversations do not move this scroll.
  useLayoutEffect(() => {
    const previous = output.current;
    if (
      previous !== null &&
      previous.starting === starting &&
      previous.queued === queued &&
      previous.runs.length === runs.length &&
      runs.every((run, index) => previous.runs[index] === run)
    ) {
      return;
    }
    output.current = { queued, runs, starting };
    if (followed.current !== conversation) {
      followed.current = conversation;
      following.current = true;
      setBehind(false);
    }
    const element = scroller.current;
    if (element === null) return;
    if (following.current) keep(element);
    else setBehind(true);
  });
  useEffect(() => {
    const element = scroller.current;
    if (element === null) return undefined;
    const listening = new AbortController();
    const options = { capture: true, passive: true, signal: listening.signal };
    const input = () => {
      acted.current = Date.now();
    };
    element.addEventListener(
      "pointerdown",
      () => {
        held.current = true;
        input();
      },
      options
    );
    const released = () => {
      if (!held.current) return;
      held.current = false;
      input();
    };
    window.addEventListener("pointerup", released, options);
    window.addEventListener("pointercancel", released, options);
    element.addEventListener("keydown", input, options);
    element.addEventListener("touchmove", input, options);
    element.addEventListener("wheel", input, options);
    const sizes = new ResizeObserver(() => {
      if (following.current && element.scrollHeight - element.clientHeight - element.scrollTop > 1) {
        keep(element);
      }
    });
    sizes.observe(element);
    if (element.firstElementChild !== null) sizes.observe(element.firstElementChild);
    return () => {
      listening.abort();
      sizes.disconnect();
    };
  }, [keep]);
  return {
    behind,
    cut,
    follow: () => {
      following.current = true;
      setBehind(false);
      if (scroller.current !== null) keep(scroller.current);
    },
    onScroll: () => {
      const element = scroller.current;
      if (element === null) return;
      setCut(element.scrollTop > 0);
      const theirs = held.current || Date.now() - acted.current < INPUT_COUNTS_MS;
      if (following.current && (!theirs || element.scrollTop === kept.current)) return;
      following.current =
        element.scrollHeight - element.scrollTop - element.clientHeight <= FOOT_SLACK;
      if (following.current) setBehind(false);
    },
    scroller,
  };
}

/** Draw the open conversation. A full table covers the enclosing panel or dialog instead of
 * its scroll box. */
export function ConversationView({ onContinue, onRetry }: ConversationActions): ReactNode {
  const going = useGoing();
  const { starting } = going;
  const ids =
    starting !== undefined && starting.follows === undefined ? [] : (going.conversation ?? []);
  const runs = ids.flatMap((id) => {
    const run = going.runs.get(id);
    return run === undefined ? [] : [run];
  });
  const queued = going.queued?.run === runs.at(-1)?.id ? going.queued : undefined;
  const scroll = useFollow(runs, starting, queued);
  const [whole, setWhole] = useState<WholeBlock>();
  const wholeRun = whole === undefined ? undefined : runs.find((run) => run.id === whole.run);
  if (whole !== undefined && (wholeRun === undefined || runWithdrawal(wholeRun) !== undefined)) {
    setWhole(undefined);
  }
  const wholeBlock = whole === undefined ? undefined : wholeRun?.frames.blocks[whole.block];
  const back = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (whole !== undefined) back.current?.focus();
  }, [whole]);
  const view = useRef<HTMLDivElement>(null);
  const [surface, setSurface] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    setSurface(view.current?.parentElement?.closest<HTMLElement>('[role="dialog"], aside') ?? null);
  }, []);
  const table =
    whole === undefined || wholeRun === undefined || wholeBlock === undefined ? null : (
      <section
        aria-label="The whole table"
        className={`absolute inset-0 z-20 flex flex-col ${surfaceBg}`}
        data-testid="going-block-whole"
        onKeyDown={(event) => {
          if (event.key !== "Escape") return;
          event.preventDefault();
          event.stopPropagation();
          setWhole(undefined);
        }}
      >
        <div className={`flex shrink-0 items-center border-b px-3 py-1.5 ${borderDefault}`}>
          <button
            className={secondaryButtonCompact}
            onClick={() => setWhole(undefined)}
            ref={back}
            type="button"
          >
            ‹ Back to the conversation
          </button>
        </div>
        <div className="min-h-0 flex-1 overflow-auto px-3 pb-3">
          <AnswerBlock
            asOf={blockTime(wholeRun.blocksAt[whole.block], wholeRun.record)}
            block={wholeBlock}
            whole
          />
        </div>
      </section>
    );
  return (
    <div className="relative flex min-h-0 flex-1 flex-col" ref={view}>
      <div
        className={`min-h-0 flex-1 overflow-y-auto px-3 pt-3 [overflow-anchor:none] ${scroll.cut ? scrollFadeTop : ""}`}
        data-cut={scroll.cut ? "true" : undefined}
        data-testid="going-conversation-view"
        onScroll={scroll.onScroll}
        ref={scroll.scroller}
      >
        <div className="pb-3" data-testid="going-conversation-turns">
          {runs.length === 0 && starting === undefined ? null : (
            <ol aria-label="Conversation" className="space-y-4" data-testid="going-conversation">
              {runs.map((run, index) => (
                <RunTurn
                  key={run.id}
                  newest={index === runs.length - 1}
                  onContinue={onContinue}
                  onRetry={onRetry}
                  onShowAll={setWhole}
                  run={run}
                />
              ))}
              {starting === undefined ? null : (
                <li className="space-y-2" data-testid="going-run-starting">
                  <Words words={starting.words} />
                  <Thinking since={starting.at} />
                </li>
              )}
            </ol>
          )}
          {queued === undefined ? null : <QueuedTurn queued={queued} />}
        </div>
      </div>
      {scroll.behind ? (
        <button
          className={`absolute bottom-3 left-1/2 -translate-x-1/2 rounded-full border px-3 py-1 text-xs font-medium shadow ${borderDefault} ${surfaceBg} ${textPrimaryOnSurface}`}
          data-testid="going-new-reply"
          onClick={scroll.follow}
          type="button"
        >
          ↓ New reply
        </button>
      ) : null}
      {table === null || surface === null ? table : createPortal(table, surface)}
    </div>
  );
}
