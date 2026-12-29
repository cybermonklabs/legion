import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

import type { Artifact, Ask } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { DefinePopover, type SelectedWords, selectedWordsIn } from "../inbox/DefinePopover";
import type { KeyBinding } from "../shell/keymap";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import type { EditorHandle } from "./editor";

export function documentPlace(
  artifact: Pick<Artifact, "id" | "kind" | "session_id"> | undefined
): DefinitionPlace | undefined {
  if (artifact === undefined || artifact.kind !== "doc" || artifact.session_id !== null) {
    return undefined;
  }
  return { document: artifact.id };
}

function enclosingAskFrame(node: Node, root: HTMLElement): HTMLElement | undefined {
  const element = node instanceof Element ? node : node.parentElement;
  const frame = element?.closest<HTMLElement>(`[data-proof-block-type="ask"]${BLOCK_ID_SELECTOR}`);
  return frame != null && root.contains(frame) ? frame : undefined;
}

function selectedBlock(root: HTMLElement | null): string | undefined {
  const selection = window.getSelection();
  if (root === null || selection === null || selection.rangeCount === 0) return undefined;
  const range = selection.getRangeAt(0);
  const start = enclosingAskFrame(range.startContainer, root);
  if (start === undefined) return undefined;
  if (enclosingAskFrame(range.endContainer, root) !== start) return undefined;
  return start.getAttribute(BLOCK_ID_ATTRIBUTE) ?? undefined;
}

export function useDocumentDefine(
  root: RefObject<HTMLElement | null>,
  place: DefinitionPlace | undefined,
  asks: readonly Pick<Ask, "block_id" | "id">[],
  retryKey: string
): { define: () => void; popover: ReactNode } {
  const [shown, setShown] = useState<
    { readonly place: DefinitionPlace; readonly words: SelectedWords } | undefined
  >(undefined);
  const latest = useRef({ asks, place });
  latest.current = { asks, place };
  const define = useCallback(() => {
    const selected = selectedWordsIn(root.current);
    const { asks: current, place: where } = latest.current;
    if (selected === null || where === undefined) return;
    const block = selectedBlock(root.current);
    const ask = block === undefined ? undefined : current.find((one) => one.block_id === block);
    const { version } = where;
    setShown({
      place:
        ask === undefined
          ? where
          : version === undefined
            ? { ask_id: ask.id }
            : { ask_id: ask.id, version },
      words: selected,
    });
  }, [root]);
  return {
    define,
    popover:
      shown === undefined ? null : (
        <DefinePopover
          column={shown.words.column}
          onClose={() => setShown(undefined)}
          place={shown.place}
          range={shown.words.range}
          rect={shown.words.rect}
          retryKey={retryKey}
          words={shown.words.words}
        />
      ),
  };
}

export function defineKey(
  root: RefObject<HTMLElement | null>,
  editor: () => EditorHandle | undefined
): KeyBinding {
  return {
    effect: "moves nothing",
    id: "define-selection",
    keys: "d",
    label: "Define selected words",
    palette: false,
    run: () => editor()?.defineSelection(),
    when: () => editor() !== undefined && selectedWordsIn(root.current) !== null,
  };
}
