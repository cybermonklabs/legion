import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import { type RefObject, useEffect } from "react";

import { listenListTyping } from "./textarea-list-keys";

/** Puts list typing on the box (`listenListTyping`). On cleanup, takes it off and cancels any
 *  pending Tab exit for the same box. The caller keeps its mounted box's ref. */
export function useTextareaListInput(field: RefObject<HTMLTextAreaElement | null>): void {
  useEffect(() => {
    const node = field.current;
    if (node === null) return;
    const stopListTyping = listenListTyping(node);
    return () => {
      stopListTyping();
      cancelListTabExit(node);
    };
  }, [field]);
}
