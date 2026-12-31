import type { ReactNode } from "react";

import type { Ask } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { skeletonBg } from "../../theme/shell-classes";
import type { AskAnswered } from "../ask-body/ask-writes";
import { askCardFailed, askCardWaits, retryAskCard, useAskCardCode } from "../inbox/ask-card-code";
import type { DocumentOwner } from "../refs/routes";
import { BLOCK_ID_ATTRIBUTE } from "./block-id";

export const CARDS_WAITING_ATTRIBUTE = "data-ask-cards-waiting";

export const MARKS_HELD_ATTRIBUTE = "data-margin-marks-held";

const ASK_BLOCK = '[data-proof-block-type="ask"]';

const WAITING = `.dispatch-doc[${CARDS_WAITING_ATTRIBUTE}]`;

const FIRST_ASK = `${WAITING} .ProseMirror > :is(${ASK_BLOCK}, :has(${ASK_BLOCK}))`;

const CARDS_WAITING_RULES = [
  `${FIRST_ASK}, ${FIRST_ASK} ~ * { display: none; }`,
  `${WAITING} [data-ask-cards-rows] { display: none; }`,
  `${WAITING}:has(.ProseMirror ${ASK_BLOCK}) [data-ask-cards-rows] { display: block; }`,
].join("\n");

function attributeValue(value: string): string {
  return value.replace(/["\\]/g, "\\$&");
}

function hiddenUntilCards(editorRoot: Element, target: Element | null): boolean {
  if (target === null || editorRoot.closest(`[${CARDS_WAITING_ATTRIBUTE}]`) === null) {
    return false;
  }
  let top: Element | null = target;
  while (top !== null && top.parentElement !== editorRoot) top = top.parentElement;
  for (let block = top; block !== null; block = block.previousElementSibling) {
    if (block.matches(ASK_BLOCK) || block.querySelector(ASK_BLOCK) !== null) return true;
  }
  return false;
}

function lastShownBlock(editorRoot: Element): Element | null {
  for (const block of editorRoot.children) {
    if (block.matches(ASK_BLOCK) || block.querySelector(ASK_BLOCK) !== null) {
      return block.previousElementSibling;
    }
  }
  return null;
}

export function keepCaretAboveCards(editorRoot: HTMLElement): () => void {
  const kept = () => {
    const selection = document.getSelection();
    const node = selection?.focusNode ?? null;
    if (selection === null || node === null || !editorRoot.contains(node)) return;
    if (!hiddenUntilCards(editorRoot, node instanceof Element ? node : node.parentElement)) return;
    const last = lastShownBlock(editorRoot);
    if (last === null) return;
    const end = document.createRange();
    end.selectNodeContents(last);
    end.collapse(false);
    selection.removeAllRanges();
    selection.addRange(end);
  };
  document.addEventListener("selectionchange", kept);
  return () => document.removeEventListener("selectionchange", kept);
}

export function blockHeldUntilCards(editorRoot: Element, blockId: string): boolean {
  return hiddenUntilCards(
    editorRoot,
    editorRoot.querySelector(`[${BLOCK_ID_ATTRIBUTE}="${attributeValue(blockId)}"]`)
  );
}

export function markHeldUntilCards(editorRoot: Element, markId: string): boolean {
  return hiddenUntilCards(
    editorRoot,
    editorRoot.querySelector(`[data-id="${attributeValue(markId)}"]`)
  );
}

export function CardsWaiting(): ReactNode {
  return (
    <>
      <style>{CARDS_WAITING_RULES}</style>
      <div aria-busy="true" className="mt-3 space-y-3" data-ask-cards-rows="">
        {[0, 1, 2, 3].map((row) => (
          // biome-ignore lint/plugin: the issue page's loading rows from app.tsx, drawn the same under the document's text while the question card's code loads
          <div className={`h-4 w-full animate-pulse rounded ${skeletonBg}`} key={row} />
        ))}
      </div>
    </>
  );
}

export function HostedAskCard({
  ask,
  onAnswered,
  owner,
}: {
  ask: Ask;
  onAnswered: AskAnswered;
  owner: DocumentOwner | undefined;
}): ReactNode {
  const code = useAskCardCode();
  if (askCardWaits(code)) return null;
  if (askCardFailed(code)) {
    return (
      <div className="mt-3" data-ask-card-code-failed="">
        <QueryError
          message="Could not load this question's card."
          onRetry={retryAskCard}
          retrying={code === "retrying"}
        />
      </div>
    );
  }
  const Card = code;
  return (
    <Card
      ask={ask}
      frame="block"
      markRead
      onAnswered={onAnswered}
      owner={owner}
      thread="collapsed"
      variant="compact"
    />
  );
}
