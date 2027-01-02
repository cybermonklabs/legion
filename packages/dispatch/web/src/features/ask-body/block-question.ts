import type { Ask, AskOption, TextRewrite, TextWording } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  Component,
  createContext,
  createElement,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { flushSync } from "react-dom";
import { compareTimestamps } from "../../lib/timestamps";
import type { DocumentWitness } from "../doc/typed-block-drawing";
import { renderWithEngine } from "../refs/markdown-engine";
import { QuestionScroll } from "./question-scroll";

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
  const height = renderedQuestionHeight(text);
  if (hidden) {
    frame.removeAttribute("data-ask-measure");
    frame.style.removeProperty("--ask-measure-width");
  }
  return height;
}

function renderedQuestionHeight(text: Element): number {
  const top = text.getBoundingClientRect().top;
  let bottom = top;
  for (const child of text.children) {
    const box = child.getBoundingClientRect();
    if (box.height > 0) bottom = Math.max(bottom, box.bottom);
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

interface ResizeProgress {
  target: number;
  step: number;
}

interface ReturnedHeights {
  readonly question: number;
  readonly marginBottom: string;
  readonly options: number | undefined;
}

interface SettledRead {
  readonly askId: string;
  readonly asked: Ask["options"];
  readonly at: string | undefined;
  readonly options: TextWording;
  readonly slot: HTMLElement;
}

interface SavedQuestion {
  readonly askId: string;
  readonly slot: HTMLElement;
  readonly runAt: string;
  readonly words: string;
  readonly snapshot: string;
}

function resizeToward(
  element: HTMLElement,
  from: number,
  target: number,
  progress: ResizeProgress,
  property: string
): void {
  const distance = target - from;
  const limit =
    progress.step === 0
      ? 7.5
      : Math.min(7.5, progress.step + (progress.target === target ? 0 : 0.75));
  const step =
    Math.abs(distance) <= 0.5 ? 0 : Math.min(limit, Math.max(0.5, Math.abs(distance) / 8));
  element.style.setProperty(
    property,
    `${step === 0 ? target : from + Math.sign(distance) * step}px`
  );
  progress.target = target;
  progress.step = step;
}

function settleReturnedHeight(
  element: HTMLElement,
  height: number,
  measure: () => number,
  editor?: { frame: HTMLElement; marginBottom: string }
): (() => void) | undefined {
  const naturalHeight = element.getBoundingClientRect().height;
  if (Math.abs(naturalHeight - height) <= 0.5) return undefined;
  const owner = editor?.frame ?? element;
  const property = editor === undefined ? "height" : "--ask-returned-height";
  const previousHeight = owner.style.getPropertyValue(property);
  const overflow = element.style.overflow;
  const measurementOffset = naturalHeight - measure();
  if (editor === undefined) {
    element.style.overflow = "clip";
  } else {
    owner.style.setProperty("--ask-returned-margin", editor.marginBottom);
    owner.setAttribute("data-ask-returned-height", "");
  }
  owner.style.setProperty(property, `${height}px`);
  const progress = { target: naturalHeight, step: 0 };
  const restore = () => {
    owner.style.setProperty(property, previousHeight);
    if (editor === undefined) {
      element.style.overflow = overflow;
    } else {
      owner.removeAttribute("data-ask-returned-height");
      owner.style.removeProperty("--ask-returned-margin");
    }
  };
  const draw = () => {
    const target = measure() + measurementOffset;
    resizeToward(owner, element.getBoundingClientRect().height, target, progress, property);
    if (progress.step > 0) pending = requestAnimationFrame(draw);
    else {
      pending = 0;
      restore();
    }
  };
  let pending = requestAnimationFrame(() => {
    pending = requestAnimationFrame(draw);
  });
  return () => {
    if (pending === 0) return;
    cancelAnimationFrame(pending);
    restore();
  };
}

function optionFieldset(root: Element | null): HTMLElement | null {
  return root?.querySelector<HTMLElement>("fieldset:has([data-ask-option])") ?? null;
}

interface HandBackScrollProps {
  readonly drawn: boolean;
  readonly frame: HTMLElement | null;
  readonly instant: boolean;
  readonly scroll: QuestionScroll;
}

class HandBackScroll extends Component<HandBackScrollProps> {
  getSnapshotBeforeUpdate({ drawn }: Readonly<HandBackScrollProps>): null {
    const { frame, instant, scroll } = this.props;
    if (drawn && !this.props.drawn && instant && frame !== null) scroll.capture(frame);
    return null;
  }

  componentDidUpdate(): void {}

  render(): ReactNode {
    return null;
  }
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
  readonly savedQuestion: SavedQuestion | undefined;
  readonly showSaved: boolean;
  readonly onSavedRendered: () => void;
  readonly ref: (box: HTMLElement | null) => void;
  readonly handBackScroll: ReactNode;
} {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const [held, setHeld] = useState<HeldRun>();
  const [released, setReleased] = useState<{
    askId: string;
    slot: HTMLElement;
    at: string | undefined;
    instant: boolean;
  }>();
  const [prepared, setPrepared] = useState<{ question: SavedQuestion; instant: boolean }>();
  const [scroll] = useState(() => new QuestionScroll());
  useLayoutEffect(() => {
    if (slot === null) return;
    return () => scroll.release();
  }, [scroll, slot]);
  const [lastRead, setLastRead] = useState<SettledRead>();
  const questionProgress = useRef<ResizeProgress>({ target: 0, step: 0 });
  const optionProgress = useRef<ResizeProgress>({ target: 0, step: 0 });
  const returnedHeights = useRef<ReturnedHeights | undefined>(undefined);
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
  const previous = lastRead?.askId === ask.id && lastRead.slot === slot ? lastRead : undefined;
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
  const savedSnapshot = savedReceipt?.snapshot;
  const pendingQuestion = useMemo<SavedQuestion | undefined>(
    () =>
      slot === null ||
      savedRunAt === undefined ||
      savedWords === undefined ||
      savedSnapshot === undefined
        ? undefined
        : { askId: ask.id, slot, runAt: savedRunAt, words: savedWords, snapshot: savedSnapshot },
    [ask.id, savedRunAt, savedSnapshot, savedWords, slot]
  );
  const preparedForReceipt =
    pendingQuestion !== undefined && prepared?.question === pendingQuestion;
  const staging = returning && !ready && pendingQuestion !== undefined && !preparedForReceipt;
  const showSaved = returning && preparedForReceipt;
  const paintSaved = showSaved && (reducedMotion || prepared?.instant === true);
  const onSavedRendered = useCallback(() => {
    if (pendingQuestion === undefined || preparedForReceipt || frame === null) return;
    scroll.capture(frame);
    setPrepared({ question: pendingQuestion, instant: false });
  }, [frame, pendingQuestion, preparedForReceipt, scroll]);
  if (paintSaved && prepared !== undefined && !prepared.instant) {
    setPrepared({ question: prepared.question, instant: true });
  }
  const savedQuestion = ready && !preparedForReceipt ? undefined : pendingQuestion;
  const holding =
    slot !== null &&
    (original !== undefined ||
      (growing
        ? (received !== undefined && received !== null) || box !== null
        : !handedBack && (box !== null || showSaved || (newRead && !ready && !staging))));
  const [lastDrawing, setLastDrawing] = useState<{
    askId: string;
    slot: HTMLElement;
    wording: string | null;
  }>();
  const editorReadyBeforePaint =
    returning && ready && pendingQuestion !== undefined && !preparedForReceipt;
  const previousDrawing =
    lastDrawing?.askId === ask.id && lastDrawing.slot === slot ? lastDrawing.wording : undefined;
  const draftStillShown = growing ? received : staging && ownReceipt ? own?.draft : undefined;
  const fallback = useEditorWording(
    holding && draftStillShown === undefined && (growing || staging) ? editor?.document : undefined,
    undefined
  );
  const drawingWording =
    !holding || showSaved
      ? undefined
      : (original?.body ??
        (editorReadyBeforePaint
          ? previousDrawing === undefined
            ? rewrite?.original.body
            : previousDrawing
          : growing || staging
            ? draftStillShown === undefined
              ? (fallback?.live ?? previous?.options.body ?? ask.question)
              : draftStillShown
            : ready && rewrite?.state !== "rewritten"
              ? (own?.draft ?? ask.question)
              : ask.question));
  const wording = drawingWording === null ? "" : drawingWording;

  if (slot === null || drawingWording === undefined) {
    if (lastDrawing !== undefined) setLastDrawing(undefined);
  } else if (
    lastDrawing?.askId !== ask.id ||
    lastDrawing.slot !== slot ||
    lastDrawing.wording !== drawingWording
  ) {
    setLastDrawing({ askId: ask.id, slot, wording: drawingWording });
  }

  if (slot === null) {
    if (lastRead !== undefined) setLastRead(undefined);
  } else if (
    !growing &&
    !holding &&
    !staging &&
    (previous === undefined ||
      previous.at !== at ||
      previous.asked !== ask.options ||
      previous.options.body !== ask.question)
  ) {
    setLastRead({
      askId: ask.id,
      asked: ask.options,
      at,
      options: { body: ask.question, options: ask.options ?? [] },
      slot,
    });
  }

  if (slot === null) {
    if (held !== undefined) setHeld(undefined);
    if (prepared !== undefined) setPrepared(undefined);
    if (released !== undefined) setReleased(undefined);
  } else if (growing) {
    if (released !== undefined) setReleased(undefined);
    if (prepared !== undefined) setPrepared(undefined);
    const prior =
      held?.askId === ask.id && held.slot === slot && held.at === runAt ? held : undefined;
    if (runAt === undefined) {
      if (held !== undefined) setHeld(undefined);
    } else if (prior === undefined || (draft !== undefined && prior.draft !== draft)) {
      setHeld({
        askId: ask.id,
        slot,
        at: runAt,
        draft,
        options: prior?.options ??
          previous?.options ?? { body: ask.question, options: ask.options ?? [] },
      });
    }
  } else if (original !== undefined) {
    if (released !== undefined) setReleased(undefined);
  } else if (!holding && !staging) {
    if (held !== undefined) setHeld(undefined);
    if (prepared !== undefined) setPrepared(undefined);
  }

  const handingBack = returning && ready;
  const returningSaved = handingBack && rewrite?.state === "rewritten";
  const returningRefused = handingBack && rewrite?.state === "failed";
  const instantResize = reducedMotion || paintSaved;
  if (
    instantResize &&
    handingBack &&
    !handedBack &&
    box !== null &&
    frame !== null &&
    slot !== null
  ) {
    if (held !== undefined) setHeld(undefined);
    setReleased({ askId: ask.id, slot, at, instant: true });
  }
  const handedBackInstantly = handedBack && released?.instant === true;

  const options = optionFieldset(root);
  const optionBox = options?.parentElement ?? null;
  const hasBox = box !== null;
  useLayoutEffect(() => {
    if (frame === null || slot === null || !hasBox) return undefined;
    const editor = frame.querySelector(":scope > [data-proof-block-content]");
    if (editor === null) return undefined;
    questionProgress.current.step = 0;
    slot.style.setProperty(
      "--ask-question-height",
      `${drawnHeight(editor, slot.getBoundingClientRect().width)}px`
    );
    frame.setAttribute("data-ask-original", "");
    return () => {
      frame.removeAttribute("data-ask-original");
      slot.style.removeProperty("--ask-question-height");
      slot.style.removeProperty("--ask-question-target");
    };
  }, [frame, hasBox, slot]);

  const locksOptions = (holding || staging) && !paintSaved;
  useLayoutEffect(() => {
    const locked = locksOptions ? (optionFieldset(root)?.parentElement ?? null) : null;
    if (locked === null) return undefined;
    optionProgress.current.step = 0;
    locked.style.height = `${locked.getBoundingClientRect().height}px`;
    locked.style.overflow = "clip";
    return () => {
      locked.style.removeProperty("height");
      locked.style.removeProperty("overflow");
    };
  }, [locksOptions, root]);

  useLayoutEffect(() => {
    if (!handedBack || hasBox || locksOptions || frame === null) return undefined;
    const heights = returnedHeights.current;
    returnedHeights.current = undefined;
    if (reducedMotion || handedBackInstantly || heights === undefined) return undefined;
    const editorBox = frame.querySelector<HTMLElement>(":scope > [data-proof-block-content]");
    const stopQuestion =
      editorBox === null
        ? undefined
        : settleReturnedHeight(
            editorBox,
            heights.question,
            () => renderedQuestionHeight(editorBox),
            { frame, marginBottom: heights.marginBottom }
          );
    const stopOptions =
      optionBox === null || options === null || heights.options === undefined
        ? undefined
        : settleReturnedHeight(
            optionBox,
            heights.options,
            () => options.getBoundingClientRect().height
          );
    return () => {
      stopQuestion?.();
      stopOptions?.();
    };
  }, [
    frame,
    handedBack,
    handedBackInstantly,
    hasBox,
    locksOptions,
    optionBox,
    options,
    reducedMotion,
  ]);

  useLayoutEffect(() => {
    if (showSaved || (handedBack && !hasBox)) scroll.restore();
  }, [handedBack, hasBox, scroll, showSaved]);

  useLayoutEffect(() => {
    if (box === null || frame === null || slot === null || !box.isConnected) return undefined;
    const drawing = box.firstElementChild;
    if (drawing === null) return undefined;
    const release = (heights?: ReturnedHeights) => {
      returnedHeights.current = heights;
      setHeld(undefined);
      setReleased({ askId: ask.id, slot, at, instant: false });
    };
    if (handingBack && instantResize) return undefined;
    if (returningSaved) {
      let pending = requestAnimationFrame(() => {
        pending = requestAnimationFrame(() => {
          if (!box.isConnected) return;
          release({
            question: box.getBoundingClientRect().height,
            marginBottom: getComputedStyle(box).marginBottom,
            options: optionBox?.getBoundingClientRect().height,
          });
        });
      });
      return () => cancelAnimationFrame(pending);
    }
    if (staging) {
      const heldHeight = slot.style.getPropertyValue("--ask-question-height");
      slot.style.setProperty("--ask-question-target", heldHeight);
      return undefined;
    }
    if (paintSaved) return undefined;
    let pending = 0;
    const draw = (): void => {
      pending = 0;
      if (!box.isConnected) return;
      const editorBox = frame.querySelector(":scope > [data-proof-block-content]");
      if (editorBox === null) return;
      const current = box.getBoundingClientRect();
      const height = handingBack
        ? drawnHeight(editorBox, current.width)
        : growing || (returning && !instantResize)
          ? Math.max(current.height, drawing.getBoundingClientRect().height)
          : !returning
            ? drawing.getBoundingClientRect().height
            : current.height;
      if (height > 0) {
        slot.style.setProperty("--ask-question-target", `${height}px`);
        if (instantResize) {
          slot.style.setProperty("--ask-question-height", `${height}px`);
          questionProgress.current.step = 0;
        } else {
          resizeToward(
            slot,
            current.height,
            height,
            questionProgress.current,
            "--ask-question-height"
          );
        }
      }
      if (optionBox !== null && options !== null) {
        const wanted = options.getBoundingClientRect().height;
        if (instantResize) {
          optionBox.style.height = `${wanted}px`;
          optionProgress.current.step = 0;
        } else {
          resizeToward(
            optionBox,
            optionBox.getBoundingClientRect().height,
            wanted,
            optionProgress.current,
            "height"
          );
        }
      }
      if (questionProgress.current.step > 0 || optionProgress.current.step > 0) {
        schedule();
      } else if (handingBack) {
        flushSync(release);
      }
    };
    function schedule(): void {
      if (pending === 0) pending = requestAnimationFrame(draw);
    }
    const resize = new ResizeObserver(schedule);
    resize.observe(drawing);
    resize.observe(frame);
    if (options !== null) resize.observe(options);
    if (returningRefused) {
      questionProgress.current.step = 0;
      optionProgress.current.step = 0;
      pending = requestAnimationFrame(() => {
        pending = requestAnimationFrame(draw);
      });
    } else {
      schedule();
    }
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
    returningRefused,
    returningSaved,
    slot,
    staging,
  ]);

  const holdOptions = growing || staging || (holding && !showSaved && (!ready || reducedMotion));
  return {
    ref: setBox,
    handBackScroll: createElement(HandBackScroll, {
      drawn: slot !== null && (drawingWording !== undefined || showSaved),
      frame,
      instant: handedBackInstantly,
      scroll,
    }),
    wording,
    savedQuestion,
    showSaved,
    onSavedRendered,
    optionWording: original ?? (holdOptions ? (previous?.options ?? own?.options) : undefined),
    saved: paintSaved,
  };
}
