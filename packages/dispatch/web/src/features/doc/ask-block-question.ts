import { useLayoutEffect, useMemo, useState } from "react";

import type { AskBlockFacts, AskBlockHost, AskBlockQuestion } from "./typed-block-drawing";

export function useAskBlockQuestion(
  host: AskBlockHost | undefined,
  facts: Pick<AskBlockFacts, "blockId" | "multiple" | "options"> | undefined,
  hosted: boolean
): AskBlockQuestion | undefined {
  const node = host?.node;
  const witness = host?.witness;
  const blockId = facts?.blockId;
  const multiple = facts?.multiple;
  const options = facts?.options;
  const editorQuestion = useMemo(() => {
    if (node === undefined || blockId === undefined || options === undefined) return undefined;
    const paragraphs = node.children.filter((child) => child.type.name === "paragraph");
    const document = node.type.schema.topNodeType.create(null, paragraphs);
    const text = document.textBetween(0, document.content.size, " ", (leaf) =>
      leaf.type.name === "hardbreak" ? "\n" : ""
    );
    return { blockId, document, multiple: multiple === true, options, text, witness };
  }, [blockId, multiple, node, options, witness]);
  const header = host?.header;
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const text = header?.parentElement?.querySelector<HTMLElement>(
      ":scope > [data-proof-block-content]"
    );
    if (!hosted || text == null) return undefined;
    const made = document.createElement("div");
    made.setAttribute("contenteditable", "false");
    made.setAttribute("data-dispatch-ask-question", "");
    made.className = text.className;
    const paragraph = getComputedStyle(text.querySelector(":scope > p") ?? text);
    const later = text.querySelector(":scope > p + p");
    for (const [name, value] of [
      ["--block-text-size", paragraph.fontSize],
      ["--block-text-leading", paragraph.lineHeight],
      ["--block-text-weight", paragraph.fontWeight],
      ["--block-text-tracking", paragraph.letterSpacing],
      ["--block-text-gap", paragraph.marginBottom],
      ["--block-text-gap-before", later === null ? "0px" : getComputedStyle(later).marginTop],
    ] as const) {
      made.style.setProperty(name, value);
    }
    text.before(made);
    setSlot(made);
    return () => {
      made.remove();
      setSlot(null);
    };
  }, [header, hosted]);
  return useMemo(
    () => (editorQuestion === undefined ? undefined : { editorQuestion, slot }),
    [editorQuestion, slot]
  );
}
