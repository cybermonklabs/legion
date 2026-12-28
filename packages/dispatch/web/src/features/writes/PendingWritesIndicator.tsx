import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { apiErrorMessage, NETWORK_ERROR_MESSAGE } from "../../api/client";
import { ARM_ON_PRESS, causedByReader, inSightNow, outOfSight } from "../../components/focus-place";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import {
  borderDefault,
  calloutWarningBorder,
  dangerText,
  secondaryButtonCompact,
  surfaceBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { KEPT_EDIT_WORDS } from "../conversation/composer-words";
import { type ComposerSend, composerSend } from "../conversation/held-sends";
import { KeptEditNotHeldError, KeptEditUncheckedError } from "../conversation/send-request";
import { focusOnDocument } from "../shell/roving";
import { conflictWords } from "./conflicts";
import { discardWrite } from "./discard-write";
import {
  notConfirmedRowNote,
  notSentRowNote,
  type RowWrite,
  SendInterruptedError,
  SendStoppedError,
} from "./keyed-write";
import { StopTrying } from "./StopTrying";
import { heldForSignOut, uploadedPercent, waitingToSend } from "./shown-writes";
import { type Copy, copiesFor, hasLostCopy, listenForCopies } from "./restart-copies";
import { EVERY_WRITE } from "./write-groups";
import { ofKind, useWriteSelection, useWrites, type Write, writeDraft } from "./write-store";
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
function refusedLine(write: RowWrite, refusal: Error): string {
  if (refusal instanceof SendInterruptedError) return notSentRowNote(write, refusal);
  if (refusal instanceof SendStoppedError) return notConfirmedRowNote(write, refusal);
  return `Not saved: ${write.label} — ${apiErrorMessage(refusal, NETWORK_ERROR_MESSAGE)}`;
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
      <button className={secondaryButtonCompact} onClick={() => copy(text)} type="button">
        {status === "copied"
          ? "Copied"
          : status === "idle"
            ? "Copy your text"
            : "Copy failed - select the text"}
      </button>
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
  const forget = useCallback(() => {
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
    const clicked = () => {
      const ended = press;
      setTimeout(() => {
        press = null;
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
    const left = held.current;
    if (left === null || left.isConnected) return;
    const box = panel.current;
    const id = heldRow.current;
    const rowSelector = id === null ? null : `[data-pending-write="${CSS.escape(id)}"]`;
    const row = rowSelector === null ? null : box?.querySelector(rowSelector);
    const back = from.current;
    forget();
    if (!focusOnDocument()) return;
    if (!causedByReader(left) || outOfSight(left)) return;
    const clips = new Map<Element, boolean>();
    const controls = [
      ...(row?.querySelectorAll<HTMLElement>("button") ?? []),
      ...(box?.querySelectorAll<HTMLElement>("button") ?? []),
    ].filter((control) => inSightNow(control, clips));
    if (focusFirst(controls)) {
      from.current = back;
      return;
    }
    focusFirst([
      back !== null && inSightNow(back, clips) ? back : null,
      document.getElementById("main-content"),
    ]);
  });
  return panel;
}

function useRestartedWrites(login: string | undefined) {
  const [copies, setCopies] = useState<Copy[]>([]);
  useEffect(() => {
    if (login === undefined) return;
    let generation = 0;
    let timer: number | undefined;
    const refresh = () => {
      const reading = ++generation;
      window.clearTimeout(timer);
      void copiesFor(login, "dispatch.write:").then((found) => {
        if (reading !== generation) return;
        setCopies(found);
        if (found.some((copy) => copy.occupied)) timer = window.setTimeout(refresh, 1000);
      }).catch(() => {
        if (reading === generation) setCopies([]);
      });
    };
    const stop = listenForCopies(refresh);
    refresh();
    return () => {
      generation++;
      stop();
      window.clearTimeout(timer);
    };
  }, [login]);
  return copies;
}

export function PendingWritesIndicator({ login }: { login?: string }): ReactNode {
  const writes = useWrites();
  const rows = useWriteSelection("indicator", [EVERY_WRITE], shown);
  const panel = usePanelFocusReturn();
  const atRisk = useSyncExternalStore(listenForCopies, hasLostCopy);
  const restarted = useRestartedWrites(login);
  if (rows.length === 0 && !atRisk && restarted.length === 0) return null;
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
      className={`w-full max-w-md rounded-xl border px-3 py-2 text-xs shadow-lg ${surfaceBg} ${
        actionable ? calloutWarningBorder : borderDefault
      }`}
      data-testid="pending-writes"
      {...ARM_ON_PRESS}
      ref={panel}
    >
      {atRisk ? <p role="alert">Some unsent changes will not survive a browser restart. Keep this tab open.</p> : null}
      {login === undefined ? null : restarted.map((copy) => {
        const kept = writes.recoveredWrite(copy, login);
        return (
          <div className="flex flex-wrap items-center gap-2" key={copy.key}>
            <span className="min-w-0 flex-1">
              {copy.occupied ? "Another tab is sending this change." :
                kept ? `${kept.label} — Not confirmed` : "This build cannot resume a saved change."}
            </span>
            {copy.occupied ? null : (
              <>
                {kept ? (
                  <button className={secondaryButtonCompact} type="button"
                    onClick={() => void writes.takeRecovered(copy, login, "retry")}>Retry</button>
                ) : (
                  <button className={secondaryButtonCompact} type="button"
                    onClick={() => window.location.reload()}>Reload</button>
                )}
                <button className={secondaryButtonCompact} type="button"
                  onClick={() => void writes.takeRecovered(copy, login, "discard")}>Discard</button>
              </>
            )}
          </div>
        );
      })}
      {out.length === 0 ? null : (
        <p aria-live="polite" className={`font-medium ${textSecondaryOnSurface}`} role="status">
          {late ? `Dispatch has not confirmed ${count} — still trying` : `Saving ${count}…`}
        </p>
      )}
      {named.length === 0 ? null : (
        <section
          aria-label="Each pending change"
          className={`max-h-48 overflow-y-auto ${out.length === 0 ? "" : "mt-2"}`}
        >
          <ul className="space-y-1">
            {named.map((row) => {
              const uploaded = uploadedPercent(row);
              const conflict = row.status === "refused" ? conflictWords(row.refusal) : undefined;
              const checking = checkingEdit(row);
              const notHeld =
                checking !== undefined &&
                row.status === "refused" &&
                row.refusal instanceof KeptEditNotHeldError;
              const draft = checking?.draft.draft.body ?? writeDraft(row);
              return (
                <li
                  className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1"
                  data-pending-write={row.id}
                  key={row.id}
                >
                  {row.status === "refused" ? (
                    <>
                      <span className={`min-w-0 flex-1 ${dangerText}`}>
                        {checking !== undefined
                          ? notHeld
                            ? KEPT_EDIT_WORDS.notHeldInPending
                            : checkFailure(row.refusal)
                          : conflict === undefined
                            ? refusedLine(row, row.refusal)
                            : `${conflict}: ${row.label}`}
                      </span>
                      {draft === undefined ? null : <DraftToCopy text={draft} />}
                      {conflict === undefined && !notHeld ? (
                        <button
                          className={secondaryButtonCompact}
                          onClick={() => writes.retry(row.id)}
                          type="button"
                        >
                          {checking === undefined ? "Retry" : KEPT_EDIT_WORDS.checkAgain}
                        </button>
                      ) : null}
                      <button
                        className={secondaryButtonCompact}
                        onClick={() => discardWrite(writes, row)}
                        type="button"
                      >
                        {DISCARD_LABEL}
                      </button>
                    </>
                  ) : checking !== undefined ? (
                    <OutLine
                      onStop={() => writes.stop(row.id)}
                      row={row}
                      text={
                        row.status === "late"
                          ? KEPT_EDIT_WORDS.checking
                          : KEPT_EDIT_WORDS.checkingNow
                      }
                    />
                  ) : heldForSignOut(row) ? (
                    <>
                      <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>
                        {row.label} — Waiting for a sign-out in another tab
                      </span>
                      {waitingToSend(row) ? (
                        <button
                          className={secondaryButtonCompact}
                          onClick={() => discardWrite(writes, row)}
                          type="button"
                        >
                          {DISCARD_LABEL}
                        </button>
                      ) : null}
                    </>
                  ) : waitingToSend(row) ? (
                    <>
                      <span className={`min-w-0 flex-1 ${textSecondaryOnSurface}`}>
                        {row.label} — Waiting to send
                      </span>
                      <button
                        className={secondaryButtonCompact}
                        onClick={() => discardWrite(writes, row)}
                        type="button"
                      >
                        {DISCARD_LABEL}
                      </button>
                    </>
                  ) : (
                    <OutLine
                      onStop={() => writes.stop(row.id)}
                      row={row}
                      text={
                        uploaded === undefined
                          ? row.label
                          : `${row.label} — Uploading… ${uploaded}%`
                      }
                    />
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}
    </section>
  );
}
