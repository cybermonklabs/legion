import { type RefObject, useEffect } from "react";

/** A document-mode row takes a selection caret, not an editor. It changes only the browser's
 * range: neither contentEditable nor a write is installed on its words. */
export function useReadOnlyTextCaret(
  wordsRef: RefObject<HTMLElement | null>,
  enabled: boolean
): void {
  useEffect(() => {
    const words = wordsRef.current;
    const row = words?.closest<HTMLElement>("[data-node-id]");
    if (!enabled || words == null || row == null) return;
    const document = words.ownerDocument;
    let active = false;
    const keydown = (event: KeyboardEvent) => {
      if (event.target !== row && event.target !== words) return;
      const selection = document.getSelection();
      if (selection === null) return;
      if (!active && event.key === "Enter") {
        event.preventDefault();
        event.stopPropagation();
        const range = document.createRange();
        range.selectNodeContents(words);
        range.collapse(true);
        selection.removeAllRanges();
        selection.addRange(range);
        active = true;
        return;
      }
      if (!active) return;
      if (event.key === "Escape") {
        event.preventDefault();
        selection.removeAllRanges();
        active = false;
        row.focus();
        return;
      }
      if (!event.key.startsWith("Arrow")) return;
      event.preventDefault();
      const backward = event.key === "ArrowLeft" || event.key === "ArrowUp";
      const vertical = event.key === "ArrowUp" || event.key === "ArrowDown";
      const movable = selection as Selection & {
        modify?: (alter: string, direction: string, granularity: string) => void;
      };
      if (movable.modify !== undefined) {
        movable.modify(
          event.shiftKey ? "extend" : "move",
          backward ? "backward" : "forward",
          vertical ? "line" : "character"
        );
        // Selection.modify can leave a non-editable surface. Clamp it back to this node.
        if (selection.focusNode !== null && !words.contains(selection.focusNode)) {
          const range = document.createRange();
          range.selectNodeContents(words);
          range.collapse(backward);
          selection.removeAllRanges();
          selection.addRange(range);
        }
        return;
      }
      // DOMs without Selection.modify still support character movement and Shift selection.
      const range = selection.rangeCount === 0 ? undefined : selection.getRangeAt(0);
      if (range === undefined || selection.focusNode === null) return;
      const prefix = document.createRange();
      prefix.selectNodeContents(words);
      prefix.setEnd(selection.focusNode, selection.focusOffset);
      let remaining = Math.max(
        0,
        Math.min((words.textContent ?? "").length, prefix.toString().length + (backward ? -1 : 1))
      );
      const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
      let text = walker.nextNode();
      while (text !== null) {
        const length = text.textContent?.length ?? 0;
        if (remaining <= length) {
          if (event.shiftKey) selection.extend(text, remaining);
          else selection.collapse(text, remaining);
          break;
        }
        remaining -= length;
        text = walker.nextNode();
      }
    };
    row.addEventListener("keydown", keydown);
    return () => row.removeEventListener("keydown", keydown);
  }, [enabled, wordsRef]);
}
