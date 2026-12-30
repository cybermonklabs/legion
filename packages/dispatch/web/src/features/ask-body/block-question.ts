import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { createContext, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { flushSync } from "react-dom";

import type { Ask, AskOption, TextRewrite, TextWording } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { DocumentWitness } from "../doc/typed-block-drawing";
import { renderWithEngine } from "../refs/markdown-engine";

interface EditorQuestion {
  readonly blockId: string;
  readonly document: ProseMirrorNode;
  readonly multiple: boolean;
  readonly options: readonly AskOption[];
  readonly text: string;
  readonly witness: DocumentWitness | undefined;
}

export const BlockQuestionSlot = createContext<{
  readonly slot: HTMLElement | null;
  readonly editorQuestion: EditorQuestion;
} | null>(null);

function comparable(text: string): string {
  return text
    .replace(/\bdispatch:\/\//giu, "")
    .normalize("NFC")
    .replace(/\s+/gu, " ")
    .trim();
}

function drawnQuestion(content: Element): string {
  const parts = Array.from(content.children).filter(
    (child) => !child.hasAttribute("data-proof-block-type")
  );
  if (parts.at(-1)?.tagName === "UL") parts.pop();
  if (content.childElementCount === 0) return content.textContent ?? "";
  return parts
    .map((part) => {
      const text = part.cloneNode(true) as Element;
      for (const br of text.querySelectorAll("br")) br.replaceWith(" ");
      return text.textContent;
    })
    .join(" ");
}

export function useBlockDraws(
  frame: Element | null,
  wording: string | undefined,
  editorQuestion?: string
): boolean {
  const [drawn, setDrawn] = useState<{
    frame: Element;
    wording: string;
    editorQuestion: string | undefined;
  }>();
  useLayoutEffect(() => {
    if (frame === null || wording === undefined) return undefined;
    let wanted = editorQuestion === undefined ? undefined : comparable(wording);
    const check = (): void => {
      const content = frame.querySelector(":scope > [data-proof-block-content]");
      const matches =
        content !== null &&
        wanted !== undefined &&
        comparable(editorQuestion ?? drawnQuestion(content)) === wanted;
      setDrawn((last) => {
        if (!matches) return undefined;
        return last?.frame === frame &&
          last.wording === wording &&
          last.editorQuestion === editorQuestion
          ? last
          : { frame, wording, editorQuestion };
      });
    };
    const stop =
      editorQuestion === undefined
        ? renderWithEngine(wording, undefined, "space", "text", ({ parsed }) => {
            wanted =
              parsed === undefined
                ? undefined
                : comparable(parsed.textBetween(0, parsed.content.size, " ", " "));
            check();
          })
        : undefined;
    check();
    const watch = new MutationObserver(check);
    watch.observe(frame, { characterData: true, childList: true, subtree: true });
    return () => {
      watch.disconnect();
      stop?.();
    };
  }, [editorQuestion, frame, wording]);
  return (
    frame === null ||
    (drawn?.frame === frame && drawn.wording === wording && drawn.editorQuestion === editorQuestion)
  );
}

function drawnHeight(text: Element, width: number): number {
  const frame = text.parentElement;
  const hidden = frame?.hasAttribute("data-ask-original") === true;
  if (hidden) {
    frame.style.setProperty("--ask-measure-width", `${width}px`);
    frame.setAttribute("data-ask-measure", "");
  }
  const top = text.getBoundingClientRect().top;
  let bottom = top;
  for (const child of text.children) {
    const box = child.getBoundingClientRect();
    if (box.height > 0) bottom = Math.max(bottom, box.bottom);
  }
  if (hidden) {
    frame.removeAttribute("data-ask-measure");
    frame.style.removeProperty("--ask-measure-width");
  }
  return bottom - top;
}

type BlockReceipt = NonNullable<TextRewrite["block_receipt"]>;

function optionsMatch(
  editor: EditorQuestion | undefined,
  ask: Pick<Ask, "multiple" | "options">,
  normalize?: (text: string) => string
): boolean {
  const options = ask.options ?? [];
  return (
    editor !== undefined &&
    editor.multiple === (ask.multiple === true) &&
    editor.options.length === options.length &&
    options.every((option, index) => {
      const shown = editor.options[index];
      return (
        shown !== undefined &&
        (normalize?.(shown.label) ?? shown.label) === (normalize?.(option.label) ?? option.label) &&
        (normalize?.(shown.description ?? "") ?? shown.description ?? "") ===
          (normalize?.(option.description ?? "") ?? option.description ?? "")
      );
    })
  );
}

function useEditorWording(document: ProseMirrorNode | undefined, saved: string | undefined) {
  const [drawn, setDrawn] = useState<{
    document: ProseMirrorNode;
    saved: string | undefined;
    live: string;
    matches: boolean;
  }>();
  useLayoutEffect(() => {
    if (document === undefined) return undefined;
    return renderWithEngine(saved ?? "", undefined, "space", "text", ({ engine, parsed }) => {
      if (engine === undefined) return;
      const live = engine.serialize(document).trim();
      setDrawn({
        document,
        live,
        saved,
        matches:
          saved !== undefined && parsed !== undefined && engine.serialize(parsed).trim() === live,
      });
    });
  }, [document, saved]);
  return drawn?.document === document && drawn?.saved === saved ? drawn : undefined;
}

const noWitness = () => () => {};

export function useBlockReceiptDrawn(
  ask: Pick<Ask, "block_id" | "multiple" | "options">,
  editor: EditorQuestion | undefined,
  receipt: BlockReceipt | undefined,
  runAt: string | undefined
): boolean {
  const scoped =
    receipt?.block_id === editor?.blockId &&
    receipt?.block_id === ask.block_id &&
    receipt !== undefined &&
    runAt !== undefined &&
    compareTimestamps(receipt.run_at, runAt) === 0
      ? receipt
      : undefined;
  const witness = scoped === undefined ? undefined : editor?.witness;
  const hasApplied = useSyncExternalStore(
    witness?.subscribe ?? noWitness,
    () => scoped !== undefined && witness?.contains(scoped.snapshot) === true
  );
  const exact = useEditorWording(
    scoped?.unchanged === true && !hasApplied ? editor?.document : undefined,
    scoped?.unchanged === true && !hasApplied ? scoped.saved : undefined
  );
  return hasApplied || (exact?.matches === true && optionsMatch(editor, ask));
}

interface Placement {
  readonly ask: Ask;
  readonly draft: string | null | undefined;
  readonly editor: EditorQuestion | undefined;
  readonly growing: boolean;
  readonly original: TextWording | undefined;
  readonly reducedMotion: boolean;
  readonly rewrite: TextRewrite | undefined;
  readonly root: Element | null;
  readonly runAt: string | undefined;
  readonly slot: HTMLElement | null;
}

interface HeldRun {
  readonly askId: string;
  readonly slot: HTMLElement;
  readonly at: string;
  readonly options: TextWording;
  readonly draft: string | null | undefined;
}

function resizeToward(
  element: HTMLElement,
  from: number,
  target: number,
  previous: number,
  property: string
): number {
  const distance = target - from;
  if (Math.abs(distance) <= 0.5) return 0;
  const limit = previous === 0 ? 7.5 : Math.min(7.5, previous + 1);
  const step = Math.min(limit, Math.max(0.5, Math.abs(distance) / 8));
  element.style.setProperty(property, `${from + Math.sign(distance) * step}px`);
  return step;
}

export function useBlockQuestionPlacement({
  ask,
  draft,
  editor,
  growing,
  original,
  reducedMotion,
  rewrite,
  root,
  runAt,
  slot,
}: Placement): {
  readonly wording: string | undefined;
  readonly optionWording: TextWording | undefined;
  readonly saved: boolean;
  readonly ref: (box: HTMLElement | null) => void;
} {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const [held, setHeld] = useState<HeldRun>();
  const [released, setReleased] = useState<{
    askId: string;
    slot: HTMLElement;
    at: string | undefined;
  }>();
  const [prepared, setPrepared] = useState<{
    askId: string;
    slot: HTMLElement;
    runAt: string;
    saved: string;
  }>();
  const lastRead = useRef<
    | {
        askId: string;
        slot: HTMLElement;
        at: string | undefined;
        options: TextWording;
      }
    | undefined
  >(undefined);
  const previousQuestionStep = useRef(0);
  const previousOptionStep = useRef(0);
  const own = held?.askId === ask.id && held.slot === slot ? held : undefined;
  const at = rewrite?.at ?? ask.edited_at ?? undefined;
  const handedBack = released?.askId === ask.id && released.slot === slot && released.at === at;
  const received =
    growing && runAt !== undefined
      ? draft === undefined && own?.at === runAt
        ? own.draft
        : draft
      : undefined;
  const receipt = !growing && rewrite?.state === "rewritten" ? rewrite.block_receipt : undefined;
  const previous =
    lastRead.current?.askId === ask.id && lastRead.current.slot === slot
      ? lastRead.current
      : undefined;
  const newRead =
    previous !== undefined &&
    at !== undefined &&
    (previous.at === undefined || compareTimestamps(at, previous.at) > 0);
  const ownReceipt =
    receipt !== undefined && own !== undefined && compareTimestamps(receipt.run_at, own.at) === 0;
  const savedReceipt =
    !handedBack &&
    receipt !== undefined &&
    receipt.block_id === ask.block_id &&
    receipt.block_id === editor?.blockId &&
    (ownReceipt || newRead)
      ? receipt
      : undefined;
  const returning = !growing && original === undefined;
  const frame = slot?.parentElement ?? null;
  const legacy = returning && rewrite?.state === "rewritten" && receipt === undefined;
  const legacyDrawn = useBlockDraws(legacy ? frame : null, ask.question, editor?.text);
  const receiptDrawn = useBlockReceiptDrawn(ask, editor, savedReceipt, savedReceipt?.run_at);
  const ready =
    savedReceipt !== undefined
      ? receiptDrawn
      : !legacy || (legacyDrawn && optionsMatch(editor, ask, comparable));
  const savedRunAt = savedReceipt?.run_at;
  const savedWords = savedReceipt?.saved;
  const preparedForReceipt =
    prepared?.askId === ask.id &&
    prepared.slot === slot &&
    prepared.runAt === savedRunAt &&
    prepared.saved === savedWords;
  const preparing =
    returning && reducedMotion && !ready && !preparedForReceipt && savedReceipt !== undefined;
  useLayoutEffect(() => {
    if (!preparing || slot === null || savedRunAt === undefined || savedWords === undefined) {
      return undefined;
    }
    return renderWithEngine(savedWords, undefined, "space", "text", ({ pending }) => {
      if (!pending) setPrepared({ askId: ask.id, slot, runAt: savedRunAt, saved: savedWords });
    });
  }, [ask.id, preparing, savedRunAt, savedWords, slot]);
  const paintSaved =
    returning && (preparedForReceipt || (reducedMotion && savedReceipt !== undefined && ready));
  const holding =
    slot !== null &&
    (original !== undefined ||
      (growing
        ? (received !== undefined && received !== null) || box !== null
        : !handedBack && (box !== null || ((newRead || ownReceipt) && !ready && !preparing))));
  const draftStillShown = growing ? received : preparing && ownReceipt ? own?.draft : undefined;
  const fallback = useEditorWording(
    holding && draftStillShown === undefined && (growing || preparing)
      ? editor?.document
      : undefined,
    undefined
  );
  const wording = !holding
    ? undefined
    : (original?.body ??
      (growing || preparing
        ? draftStillShown === undefined
          ? (fallback?.live ?? previous?.options.body ?? ask.question)
          : (draftStillShown ?? "")
        : ready && rewrite?.state !== "rewritten"
          ? (own?.draft ?? ask.question)
          : (savedReceipt?.saved ?? ask.question)));

  useLayoutEffect(() => {
    if (slot === null) {
      lastRead.current = undefined;
    } else if (!growing && !holding && !preparing) {
      lastRead.current = {
        askId: ask.id,
        slot,
        at,
        options: { body: ask.question, options: ask.options ?? [] },
      };
    }
  }, [ask.id, ask.options, ask.question, at, growing, holding, preparing, slot]);

  useLayoutEffect(() => {
    if (slot === null) {
      setHeld(undefined);
      setPrepared(undefined);
      setReleased(undefined);
    } else if (growing) {
      setReleased(undefined);
      setPrepared(undefined);
      setHeld((last) => {
        if (runAt === undefined) return undefined;
        const prior =
          last?.askId === ask.id && last.slot === slot && last.at === runAt ? last : undefined;
        if (prior !== undefined && (draft === undefined || prior.draft === draft)) return prior;
        return {
          askId: ask.id,
          slot,
          at: runAt,
          draft,
          options: prior?.options ??
            previous?.options ?? { body: ask.question, options: ask.options ?? [] },
        };
      });
    } else if (original !== undefined) {
      setReleased(undefined);
    } else if (!holding && !preparing) {
      setHeld(undefined);
      setPrepared(undefined);
    }
  }, [
    ask.id,
    ask.options,
    ask.question,
    draft,
    growing,
    holding,
    original,
    preparing,
    previous?.options,
    runAt,
    slot,
  ]);

  const options = root?.querySelector<HTMLElement>("fieldset:has([data-ask-option])") ?? null;
  const optionBox = options?.parentElement ?? null;
  useLayoutEffect(() => {
    if (frame === null || box === null || !box.isConnected) return undefined;
    const editor = frame.querySelector(":scope > [data-proof-block-content]");
    if (editor === null) return undefined;
    previousQuestionStep.current = 0;
    previousOptionStep.current = 0;
    box.style.setProperty(
      "--ask-question-height",
      `${drawnHeight(editor, box.getBoundingClientRect().width)}px`
    );
    box.style.overflow = "clip";
    if (optionBox !== null) {
      optionBox.style.height = `${optionBox.getBoundingClientRect().height}px`;
      optionBox.style.overflow = "clip";
    }
    frame.setAttribute("data-ask-original", "");
    return () => {
      frame.removeAttribute("data-ask-original");
      box.style.removeProperty("--ask-question-height");
      box.style.removeProperty("--ask-question-target");
      box.style.removeProperty("overflow");
      optionBox?.style.removeProperty("height");
      optionBox?.style.removeProperty("overflow");
    };
  }, [box, frame, optionBox]);

  const handingBack = returning && ready;
  const instantResize = reducedMotion || paintSaved;
  useLayoutEffect(() => {
    if (box === null || frame === null || slot === null || !box.isConnected) return undefined;
    const drawing = box.firstElementChild;
    if (drawing === null) return undefined;
    if (instantResize && handingBack) {
      setHeld(undefined);
      setReleased({ askId: ask.id, slot, at });
      return undefined;
    }
    if (paintSaved) optionBox?.style.removeProperty("height");
    let pending = 0;
    const draw = (): void => {
      pending = 0;
      if (!box.isConnected) return;
      const current = box.getBoundingClientRect();
      const editor = frame.querySelector(":scope > [data-proof-block-content]");
      if (editor === null) return;
      const height = handingBack
        ? drawnHeight(editor, current.width)
        : growing || (returning && !instantResize)
          ? Math.max(current.height, drawing.getBoundingClientRect().height)
          : paintSaved || !returning
            ? drawing.getBoundingClientRect().height
            : current.height;
      if (height > 0) {
        box.style.setProperty("--ask-question-target", `${height}px`);
        if (instantResize) {
          box.style.setProperty("--ask-question-height", `${height}px`);
          previousQuestionStep.current = 0;
        } else {
          previousQuestionStep.current = resizeToward(
            box,
            current.height,
            height,
            previousQuestionStep.current,
            "--ask-question-height"
          );
        }
      }
      if (optionBox !== null && options !== null) {
        const wanted = options.getBoundingClientRect().height;
        if (instantResize) {
          if (!paintSaved) optionBox.style.height = `${wanted}px`;
          previousOptionStep.current = 0;
        } else {
          previousOptionStep.current = resizeToward(
            optionBox,
            optionBox.getBoundingClientRect().height,
            wanted,
            previousOptionStep.current,
            "height"
          );
        }
      }
      if (previousQuestionStep.current > 0 || previousOptionStep.current > 0) {
        schedule();
      } else if (handingBack) {
        flushSync(() => {
          setHeld(undefined);
          setReleased({ askId: ask.id, slot, at });
        });
      }
    };
    function schedule(): void {
      if (pending === 0) pending = requestAnimationFrame(draw);
    }
    const resize = new ResizeObserver(schedule);
    resize.observe(drawing);
    resize.observe(frame);
    if (options !== null) resize.observe(options);
    schedule();
    return () => {
      cancelAnimationFrame(pending);
      resize.disconnect();
    };
  }, [
    ask.id,
    at,
    box,
    frame,
    growing,
    handingBack,
    instantResize,
    optionBox,
    options,
    paintSaved,
    returning,
    slot,
  ]);

  const holdOptions = growing || (holding && !paintSaved && (!ready || reducedMotion));
  return {
    ref: setBox,
    wording,
    optionWording: original ?? (holdOptions ? (previous?.options ?? own?.options) : undefined),
    saved: paintSaved,
  };
}
