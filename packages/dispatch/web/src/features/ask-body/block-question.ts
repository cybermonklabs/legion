import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { useQuery } from "@tanstack/react-query";
import { createContext, useLayoutEffect, useMemo, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { api } from "../../api/client";
import type { Ask, AskOption, TextWording } from "../../api/types";
import { blockQuestionMarkdown } from "../inbox/block-question";
import { renderWithEngine } from "../refs/markdown-engine";

interface EditorQuestion {
  readonly document: ProseMirrorNode;
  readonly options: readonly AskOption[];
  readonly text: string;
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

function drawnHeight(text: Element, width: number): number {
  const frame = text.parentElement;
  const hidden = frame?.hasAttribute("data-ask-original") === true;
  if (hidden) {
    frame?.style.setProperty("--ask-measure-width", `${width}px`);
    frame?.setAttribute("data-ask-measure", "");
  }
  const top = text.getBoundingClientRect().top;
  let bottom = top;
  for (const child of text.children) {
    const box = child.getBoundingClientRect();
    if (box.height > 0) bottom = Math.max(bottom, box.bottom);
  }
  if (hidden) {
    frame?.removeAttribute("data-ask-measure");
    frame?.style.removeProperty("--ask-measure-width");
  }
  return bottom - top;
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

export function useBlockQuestionWording(
  ask: Ask,
  editor: EditorQuestion | undefined,
  growing: boolean,
  original: TextWording | undefined
): { editorReady: boolean; saved: string | undefined; original: string | undefined } {
  const artifact = ask.block_artifact?.id;
  const block = ask.block_id;
  const rewritten = ask.rewrite?.state === "rewritten";
  const textMatches = editor !== undefined && comparable(editor.text) === comparable(ask.question);
  const options = ask.options ?? [];
  const optionsMatch =
    editor?.options.length === options.length &&
    options.every((option, index) => {
      const shown = editor.options[index];
      return (
        shown !== undefined &&
        comparable(shown.label) === comparable(option.label) &&
        comparable(shown.description ?? "") === comparable(option.description ?? "")
      );
    });
  const read = useQuery({
    enabled:
      editor !== undefined &&
      artifact !== undefined &&
      block != null &&
      (rewritten || !textMatches),
    queryFn: () => api.getArtifactTextWithBlocks(artifact ?? ""),
    queryKey: ["artifact", artifact, "text-with-blocks", ask.edited_at],
  }).data;
  const markdown = useMemo(
    () =>
      read === undefined || block == null
        ? undefined
        : blockQuestionMarkdown(read.markdown, read.blocks ?? [], block),
    [block, read]
  );
  const [drawn, setDrawn] = useState<{
    readonly editor: ProseMirrorNode;
    readonly live: string;
    readonly markdown: string | undefined;
    readonly saved: string | undefined;
    readonly same: boolean;
    readonly words: string;
  }>();
  useLayoutEffect(() => {
    if (editor === undefined) return undefined;
    return renderWithEngine(markdown ?? "", undefined, "space", "text", ({ engine, parsed }) => {
      if (engine === undefined) return;
      const live = engine.serialize(editor.document).trim();
      const saved =
        markdown !== undefined &&
        parsed !== undefined &&
        comparable(parsed.textBetween(0, parsed.content.size, " ", " ")) ===
          comparable(ask.question)
          ? markdown
          : undefined;
      setDrawn({
        editor: editor.document,
        live,
        markdown,
        saved,
        same:
          saved !== undefined && parsed !== undefined && engine.serialize(parsed).trim() === live,
        words: ask.question,
      });
    });
  }, [ask.question, editor, markdown]);
  const current = drawn?.editor === editor?.document ? drawn : undefined;
  const authoritative =
    drawn?.markdown === markdown && drawn?.words === ask.question ? drawn.saved : undefined;
  const committed = authoritative ?? current?.live;
  const started = useRef(false);
  const [before, setBefore] = useState<{ askId: string; words: string; markdown: string }>();
  useLayoutEffect(() => {
    if (growing && !started.current && committed !== undefined) {
      setBefore({ askId: ask.id, words: ask.question, markdown: committed });
      started.current = true;
    } else if (!growing) {
      started.current = false;
    }
  }, [ask.id, ask.question, committed, growing]);
  const previous =
    before?.askId === ask.id &&
    ask.rewrite !== undefined &&
    comparable(before.words) === comparable(ask.rewrite.original.body)
      ? before.markdown
      : undefined;
  const originalMarkdown =
    original === undefined
      ? undefined
      : before?.askId === ask.id && comparable(before.words) === comparable(original.body)
        ? before.markdown
        : editor !== undefined && comparable(editor.text) === comparable(original.body)
          ? (current?.live ?? original.body)
          : original.body;
  return {
    editorReady:
      editor === undefined ||
      (textMatches &&
        (!rewritten || optionsMatch) &&
        (authoritative !== undefined
          ? current?.same === true
          : !rewritten || artifact === undefined)),
    original: originalMarkdown,
    saved: authoritative ?? (rewritten && !growing ? previous : undefined) ?? current?.live,
  };
}

interface Placement {
  readonly askId: string;
  readonly draft: string | undefined;
  readonly editorReady: boolean;
  readonly growing: boolean;
  readonly original: string | undefined;
  readonly readingDraft: boolean;
  readonly root: Element | null;
  readonly saved: string | undefined;
  readonly slot: HTMLElement | null;
}

export function useBlockQuestionPlacement({
  askId,
  draft,
  editorReady,
  growing,
  original,
  readingDraft,
  root,
  saved,
  slot,
}: Placement): {
  readonly wording: string | undefined;
  readonly ref: (box: HTMLElement | null) => void;
} {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const [held, setHeld] = useState<{ askId: string; text: string | undefined }>();
  const previousStep = useRef(0);
  const own = held?.askId === askId ? held : undefined;
  const received = original ?? draft ?? (!editorReady && own !== undefined ? saved : undefined);
  const wording = received ?? (own?.text === undefined ? undefined : (saved ?? own.text));
  useLayoutEffect(() => {
    if (
      slot === null ||
      (!growing && editorReady && own?.text === undefined && received === undefined)
    ) {
      setHeld(undefined);
    } else if (received !== undefined || growing || readingDraft) {
      setHeld((last) =>
        last?.askId === askId && (received === undefined || last.text === received)
          ? last
          : { askId, text: received }
      );
    }
  }, [askId, editorReady, growing, own?.text, readingDraft, received, slot]);

  const frame = slot?.parentElement;
  useLayoutEffect(() => {
    if (frame == null || box === null || !box.isConnected) return undefined;
    const editor = frame.querySelector(":scope > [data-proof-block-content]");
    if (editor === null) return undefined;
    previousStep.current = 0;
    box.style.setProperty(
      "--ask-question-height",
      `${drawnHeight(editor, box.getBoundingClientRect().width)}px`
    );
    box.style.overflow = "clip";
    frame.setAttribute("data-ask-original", "");
    return () => {
      frame.removeAttribute("data-ask-original");
      box.style.removeProperty("--ask-question-height");
      box.style.removeProperty("--ask-question-target");
      box.style.removeProperty("overflow");
    };
  }, [box, frame]);

  useLayoutEffect(() => {
    if (box === null || frame == null || !box.isConnected) return undefined;
    const drawing = box.firstElementChild;
    if (drawing === null) return undefined;
    const returning = !growing && original === undefined && draft === undefined;
    const handingBack = returning && editorReady;
    if (handingBack) {
      box.style.setProperty("--ask-question-height", `${box.getBoundingClientRect().height}px`);
      box.style.removeProperty("--ask-question-target");
    }
    const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const options = root?.querySelector("fieldset:has([data-ask-option])");
    let pending = 0;
    const draw = (): void => {
      pending = 0;
      if (!box.isConnected) return;
      const current = box.getBoundingClientRect();
      const editor = frame.querySelector(":scope > [data-proof-block-content]");
      if (editor === null) return;
      const natural = drawing.getBoundingClientRect().height;
      const height = handingBack
        ? drawnHeight(editor, current.width)
        : growing || returning
          ? Math.max(current.height, natural)
          : natural;
      if (height <= 0) return;
      if (!handingBack) box.style.setProperty("--ask-question-target", `${height}px`);
      const difference = height - current.height;
      const reduced = motion?.matches === true;
      const fits = Math.abs(difference) <= 0.5;
      const optionsHeight = options?.parentElement?.getBoundingClientRect().height;
      const optionsFit =
        optionsHeight === undefined ||
        Math.abs(optionsHeight - (options?.getBoundingClientRect().height ?? 0)) <= 0.5;
      if (handingBack && (reduced || (fits && optionsFit))) {
        flushSync(() => setHeld(undefined));
      } else if (!fits) {
        const limit = previousStep.current === 0 ? 8 : Math.min(8, previousStep.current + 1);
        const step = Math.min(limit, Math.max(0.5, Math.abs(difference) / 8));
        previousStep.current = reduced ? 0 : step;
        box.style.setProperty(
          "--ask-question-height",
          `${reduced ? height : current.height + Math.sign(difference) * step}px`
        );
        if (!reduced) schedule();
      } else {
        previousStep.current = 0;
        if (reduced) box.style.setProperty("--ask-question-height", `${height}px`);
        if (handingBack) schedule();
      }
    };
    function schedule(): void {
      if (pending === 0) pending = requestAnimationFrame(draw);
    }
    const resize = new ResizeObserver(schedule);
    resize.observe(drawing);
    resize.observe(frame);
    motion?.addEventListener("change", schedule);
    schedule();
    return () => {
      cancelAnimationFrame(pending);
      resize.disconnect();
      motion?.removeEventListener("change", schedule);
    };
  }, [box, draft, editorReady, frame, growing, original, root]);

  return { ref: setBox, wording };
}
