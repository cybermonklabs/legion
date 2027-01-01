import { Button } from "@legion/design/ui";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
} from "react";

import {
  ApiError,
  alwaysUnderKey,
  apiErrorMessage,
  isPreconditionFailed,
  NETWORK_ERROR_MESSAGE,
  type WriteRequest,
} from "../../api/client";
import {
  ARM_ON_PRESS,
  causedByReader,
  controlOfPress,
  focusOwnStop,
  giveFocusOnWhenGone,
  inSightNow,
  isIdle,
  outOfSight,
  pressOfWrite,
  returnFromPlaceOf,
} from "../../components/focus-place";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { landOnPageMain } from "../../lib/page-main";
import {
  borderDefault,
  calloutWarningBorder,
  dangerText,
  pressClearance,
  pressClearanceAbove,
  pressClearanceStack,
  surfaceBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { KEPT_EDIT_WORDS } from "../conversation/composer-words";
import { type ComposerSend, composerSend } from "../conversation/held-sends";
import { KeptEditNotHeldError, KeptEditUncheckedError } from "../conversation/send-request";
import { useRetryRefusal } from "../doc/review-write";
import { type ItemPress, useItemPress, useNotedPresses } from "../inbox/second-press";
import { focusOnDocument } from "../shell/roving";
import { conflictWords } from "./conflicts";
import { discardWrite } from "./discard-write";
import {
  endedWithoutVerdict,
  NothingSentError,
  notConfirmedRowAnswer,
  notConfirmedRowNote,
  notSentRowNote,
  retryCanHelp,
  SendInterruptedError,
} from "./keyed-write";
import { StopTrying } from "./StopTrying";
import { heldForSignOut, uploadedPercent, waitingToSend } from "./shown-writes";
import { EVERY_WRITE } from "./write-groups";
import {
  ofKind,
  pressStillReaders,
  refusalNote,
  retryWords,
  useWriteSelection,
  useWrites,
  type Write,
  type Writes,
  writeDraft,
} from "./write-store";
import { DISCARD_LABEL } from "./write-words";

function checkingEdit(row: Write): ComposerSend | undefined {
  const detail = ofKind(row, composerSend)?.detail;
  return detail?.request.edit?.olderBuild === true ? detail : undefined;
}

function checkFailure(refusal: Error): string {
  return refusal instanceof KeptEditUncheckedError
    ? `${KEPT_EDIT_WORDS.readFailed} ${apiErrorMessage(refusal.cause, NETWORK_ERROR_MESSAGE)}`
    : KEPT_EDIT_WORDS.stopped;
}

const REPLACED_SINCE =
  "the version it replaces is no longer the current one. Read what is there now, then make this change again.";

function refusedLine(row: Write, refusal: Error, request: WriteRequest | undefined): string {
  const change = request !== undefined && !alwaysUnderKey(request.method);
  const repeatActsAgain = request?.repeatActsAgain;
  const words = retryWords(row);
  if (refusal instanceof SendInterruptedError) {
    return notSentRowNote({ ...row, change, repeatActsAgain, words }, refusal);
  }
  const unanswered = refusal instanceof NothingSentError ? refusal.message : NETWORK_ERROR_MESSAGE;
  const answer = apiErrorMessage(refusal, unanswered);
  const conflict = conflictWords(refusal);
  if (conflict !== undefined) {
    return endedWithoutVerdict(refusal)
      ? notConfirmedRowAnswer({ ...row, lastAnswer: refusalNote(row) ?? answer })
      : `${conflict}: ${row.label}`;
  }
  if (endedWithoutVerdict(refusal)) {
    const saysWhy = words === undefined || !retryCanHelp(refusal);
    const lastAnswer = refusal instanceof ApiError && saysWhy ? answer : undefined;
    return notConfirmedRowNote({ ...row, change, lastAnswer, repeatActsAgain, words }, refusal);
  }
  const why = isPreconditionFailed(refusal) ? REPLACED_SINCE : (refusalNote(row) ?? answer);
  return `Not saved: ${row.label} — ${why}`;
}

function DraftToCopy({ text }: { text: string }): ReactNode {
  const { copy, status } = useCopyFeedback();
  const id = useId();
  return (
    <span className="block basis-full space-y-1">
      <span className="block" id={id}>
        Your text:
      </span>
      <span
        aria-labelledby={id}
        className={`block max-h-32 overflow-y-auto whitespace-pre-wrap border-l-2 pl-2 ${borderDefault} ${textSecondaryOnSurface}`}
        role="note"
      >
        {text}
      </span>
      <span className={`block ${pressClearanceAbove}`}>
        <Button onClick={() => copy(text)} variant="secondary-compact">
          {status === "copied"
            ? "Copied"
            : status === "idle"
              ? "Copy your text"
              : "Copy failed - select the text"}
        </Button>
      </span>
    </span>
  );
}

function OutLine({
  onStop,
  row,
  text,
}: {
  onStop: () => void;
  row: Write;
  text: string;
}): ReactNode {
  return (
    <>
      <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>{text}</span>
      {row.status === "late" ? <StopTrying onStop={onStop} stopping={row.stopping} /> : null}
    </>
  );
}

function RefusedActions({
  press,
  retry,
  row,
}: {
  press: ItemPress;
  retry: string | undefined;
  row: Write;
}): ReactNode {
  const writes = useWrites();
  const reasonId = useId();
  const refusal = useRetryRefusal(row.id);
  return (
    <>
      {retry === undefined ? null : (
        <Button
          data-acts-at-once=""
          onClick={() => press.press("retry", () => writes.retry(row.id))}
          refused={refusal === null ? undefined : { id: reasonId, words: refusal }}
          variant="secondary-compact"
        >
          {retry}
        </Button>
      )}
      <Button
        data-acts-at-once=""
        onClick={() => press.cancel(() => discardWrite(writes, row))}
        variant="secondary-compact"
      >
        {DISCARD_LABEL}
      </Button>
      {retry === undefined || refusal === null ? null : (
        <span className={`basis-full ${textSecondaryOnSurface}`} id={reasonId}>
          {refusal}
        </span>
      )}
    </>
  );
}

function shown(rows: readonly Write[]): readonly Write[] {
  return rows.filter(
    (row) =>
      row.presentation === "indicator" &&
      row.status !== "made" &&
      !(row.status === "refused" && row.claimed)
  );
}

function focusFirst(candidates: Iterable<HTMLElement | null>): boolean {
  for (const candidate of candidates) {
    candidate?.focus({ preventScroll: true });
    if (candidate !== null && document.activeElement === candidate) return true;
  }
  return false;
}

function usePanelFocusReturn(): RefObject<HTMLElement | null> {
  const panel = useRef<HTMLElement>(null);
  const held = useRef<Element | null>(null);
  const heldRow = useRef<string | null>(null);
  const from = useRef<HTMLElement | null>(null);
  const clickedOn = useRef<{
    readonly back: ReturnType<typeof returnFromPlaceOf>;
    readonly control: HTMLElement;
    stayed: boolean;
  } | null>(null);
  const forget = useCallback(() => {
    clickedOn.current = null;
    held.current = null;
    heldRow.current = null;
    from.current = null;
  }, []);
  useEffect(() => {
    const inPanel = (target: EventTarget | null): target is Element =>
      target instanceof Element && panel.current?.contains(target) === true;
    let press: "panel" | "elsewhere" | null = null;
    const focused = (event: FocusEvent) => {
      const { relatedTarget, target } = event;
      if (press === "panel" || !inPanel(target)) {
        forget();
        return;
      }
      clickedOn.current = null;
      if (held.current === null) {
        from.current = relatedTarget instanceof HTMLElement ? relatedTarget : null;
      }
      held.current = target;
      heldRow.current =
        target.closest("[data-pending-write]")?.getAttribute("data-pending-write") ?? null;
    };
    const pressed = (event: PointerEvent) => {
      press = inPanel(event.target) ? "panel" : "elsewhere";
    };
    const clicked = (event: MouseEvent) => {
      const ended = press;
      const control = event.detail > 0 ? controlOfPress(event) : null;
      if (control !== null && control !== held.current && inPanel(control)) {
        clickedOn.current = { back: returnFromPlaceOf(control), control, stayed: false };
      }
      setTimeout(() => {
        press = null;
        const last = clickedOn.current;
        if (last !== null) last.stayed = last.control.isConnected;
        if (ended === "elsewhere" && !inPanel(document.activeElement)) forget();
      });
    };
    const endPress = () => {
      press = null;
    };
    document.addEventListener("focusin", focused, true);
    document.addEventListener("pointerdown", pressed, true);
    document.addEventListener("click", clicked, true);
    document.addEventListener("pointercancel", endPress, true);
    document.addEventListener("keydown", endPress, true);
    return () => {
      document.removeEventListener("focusin", focused, true);
      document.removeEventListener("pointerdown", pressed, true);
      document.removeEventListener("click", clicked, true);
      document.removeEventListener("pointercancel", endPress, true);
      document.removeEventListener("keydown", endPress, true);
    };
  }, [forget]);
  useLayoutEffect(() => {
    const landOnPage = () => landOnPageMain(document.getElementById("main-content"));
    const clicked = clickedOn.current;
    if (clicked !== null && !clicked.control.isConnected) {
      forget();
      const outlastsPress = clicked.stayed || pressStillReaders(pressOfWrite());
      const lands = outlastsPress && causedByReader(clicked.control);
      if (lands && focusOnDocument() && !clicked.back(null, isIdle)) landOnPage();
      return;
    }
    const left = held.current;
    if (left === null || left.isConnected) return;
    const box = panel.current;
    const id = heldRow.current;
    const rowSelector = id === null ? null : `[data-pending-write="${CSS.escape(id)}"]`;
    const row = rowSelector === null ? null : box?.querySelector(rowSelector);
    const back = from.current;
    forget();
    if (!focusOnDocument()) return;
    if (!causedByReader(left)) return;
    if (outOfSight(left)) {
      if (box === null) landOnPage();
      else focusOwnStop(box);
      return;
    }
    const clips = new Map<Element, boolean>();
    const controls = [
      ...(row?.querySelectorAll<HTMLElement>("button") ?? []),
      ...(box?.querySelectorAll<HTMLElement>("button") ?? []),
    ].filter((control) => inSightNow(control, clips));
    if (focusFirst(controls)) {
      from.current = back;
      return;
    }
    if (back !== null && inSightNow(back, clips) && focusFirst([back])) {
      giveFocusOnWhenGone(pressOfWrite(), back, landOnPage);
    } else landOnPage();
  });
  return panel;
}

function PendingRow({ row, writes }: { row: Write; writes: Writes }): ReactNode {
  const press = useItemPress(`write ${row.id}`);
  const uploaded = uploadedPercent(row);
  const checking = checkingEdit(row);
  const notHeld =
    checking !== undefined &&
    row.status === "refused" &&
    row.refusal instanceof KeptEditNotHeldError;
  const draft = checking?.draft.draft.body ?? writeDraft(row);
  return (
    <li
      className={`flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance}`}
      data-pending-write={row.id}
    >
      {row.status === "refused" ? (
        <>
          <span aria-live="polite" className={`min-w-0 flex-1 ${dangerText}`}>
            {checking !== undefined
              ? notHeld
                ? KEPT_EDIT_WORDS.notHeldInPending
                : checkFailure(row.refusal)
              : refusedLine(row, row.refusal, writes.requestOf(row.id))}
          </span>
          {draft === undefined ? null : <DraftToCopy text={draft} />}
          <RefusedActions
            press={press}
            retry={
              notHeld || !retryCanHelp(row.refusal)
                ? undefined
                : checking === undefined
                  ? "Retry"
                  : KEPT_EDIT_WORDS.checkAgain
            }
            row={row}
          />
        </>
      ) : checking !== undefined ? (
        <OutLine
          onStop={() => press.cancel(() => writes.stop(row.id))}
          row={row}
          text={row.status === "late" ? KEPT_EDIT_WORDS.checking : KEPT_EDIT_WORDS.checkingNow}
        />
      ) : heldForSignOut(row) ? (
        <>
          <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>
            {row.label} — Waiting for a sign-out in another tab
          </span>
          {waitingToSend(row) ? (
            <Button
              data-acts-at-once=""
              onClick={() => press.cancel(() => discardWrite(writes, row))}
              variant="secondary-compact"
            >
              {DISCARD_LABEL}
            </Button>
          ) : null}
        </>
      ) : waitingToSend(row) ? (
        <>
          <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>
            {row.label} — Waiting to send
          </span>
          <Button
            data-acts-at-once=""
            onClick={() => press.cancel(() => discardWrite(writes, row))}
            variant="secondary-compact"
          >
            {DISCARD_LABEL}
          </Button>
        </>
      ) : (
        <OutLine
          onStop={() => press.cancel(() => writes.stop(row.id))}
          row={row}
          text={uploaded === undefined ? row.label : `${row.label} — Uploading… ${uploaded}%`}
        />
      )}
    </li>
  );
}

export function PendingWritesIndicator(): ReactNode {
  useNotedPresses();
  const writes = useWrites();
  const rows = useWriteSelection("indicator", [EVERY_WRITE], shown);
  const panel = usePanelFocusReturn();
  if (rows.length === 0) return null;
  const out = rows.filter(
    (row) =>
      checkingEdit(row) === undefined &&
      row.status !== "refused" &&
      !waitingToSend(row) &&
      !heldForSignOut(row)
  );
  const late = out.some((row) => row.status === "late" && uploadedPercent(row) === undefined);
  const named = rows.filter(
    (row) =>
      checkingEdit(row) !== undefined ||
      row.status === "late" ||
      row.status === "refused" ||
      heldForSignOut(row) ||
      waitingToSend(row) ||
      uploadedPercent(row) !== undefined
  );
  const count = out.length === 1 ? "1 change" : `${out.length} changes`;
  const actionable = rows.some((row) => row.status === "late" || row.status === "refused");
  return (
    <section
      aria-label="Pending changes"
      className={`w-full max-w-md rounded-lg border px-3 py-2 text-xs shadow-lg ${surfaceBg} ${
        actionable ? calloutWarningBorder : borderDefault
      }`}
      data-testid="pending-writes"
      {...ARM_ON_PRESS}
      ref={panel}
    >
      {out.length === 0 ? null : (
        <p aria-live="polite" className={`font-medium ${textSecondaryOnSurface}`} role="status">
          {late ? `Dispatch has not confirmed ${count} — still trying` : `Saving ${count}…`}
        </p>
      )}
      {named.length === 0 ? null : (
        <section
          aria-label="Each pending change"
          className={`-m-1 max-h-50 overflow-y-auto p-1 xl:any-pointer-coarse:py-2 ${out.length === 0 ? "" : "mt-1"}`}
        >
          <ul className={`space-y-1 ${pressClearanceStack}`}>
            {named.map((row) => (
              <PendingRow key={row.id} row={row} writes={writes} />
            ))}
          </ul>
        </section>
      )}
    </section>
  );
}
