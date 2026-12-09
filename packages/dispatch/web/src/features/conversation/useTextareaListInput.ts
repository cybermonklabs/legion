import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import { type RefObject, useEffect } from "react";

import { textareaListInput } from "./textarea-list-tab";

/** Reads list typing from the box's native `beforeinput`: React's `onBeforeInput` is the
 *  `textInput` event, which carries no input type. On cleanup, removes that listener and cancels
 *  any pending Tab exit for the same box. The caller keeps its mounted box's ref. */
export function useTextareaListInput(field: RefObject<HTMLTextAreaElement | null>): void {
  useEffect(() => {
    const node = field.current;
    if (node === null) return;
    const listInput = (event: InputEvent) => textareaListInput(event, node);
    node.addEventListener("beforeinput", listInput);
    return () => {
      node.removeEventListener("beforeinput", listInput);
      cancelListTabExit(node);
    };
  }, [field]);
}
