import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { drawnTree } from "./task-comments";
import type { PaintMarkdown } from "./useRenderedMarkdown";

function unmarkedText(node: ProseMirrorNode): string | undefined {
  let text = "";
  for (let child = 0; child < node.content.childCount; child += 1) {
    const inline = node.content.child(child);
    if (!inline.isText || inline.marks.length > 0) return undefined;
    text += inline.text ?? "";
  }
  return text;
}

export const paintInlineMarkdown: PaintMarkdown = (
  element,
  parsed,
  { serializer },
  taskComments,
  beforeAttach
) => {
  if (typeof __DISPATCH_TEST_HOOKS__ !== "undefined" && __DISPATCH_TEST_HOOKS__) {
    window.__taskDrawingProbe?.("paintInlineMarkdown", parsed, taskComments);
  }
  const line = document.createDocumentFragment();
  const drawn = drawnTree(parsed, taskComments);
  let first = true;
  let plain = "";
  const putThePlainWordsIn = (): void => {
    if (plain !== "") {
      line.appendChild(document.createTextNode(plain));
      plain = "";
    }
  };
  drawn.descendants((node) => {
    if (!node.isTextblock) return true;
    if (node.content.size === 0) return false;
    if (!first) plain += " ";
    first = false;
    const isCode = node.type.spec.code === true;
    const words = isCode ? undefined : unmarkedText(node);
    if (words !== undefined) {
      plain += words;
      return false;
    }
    putThePlainWordsIn();
    const content = serializer.serializeFragment(node.content);
    if (isCode) {
      const code = document.createElement("code");
      const language = node.attrs.language;
      if (typeof language === "string" && language.length > 0) code.dataset.language = language;
      code.appendChild(content);
      line.appendChild(code);
    } else {
      line.appendChild(content);
    }
    return false;
  });
  putThePlainWordsIn();
  for (const br of line.querySelectorAll("br")) {
    br.replaceWith(document.createTextNode(" "));
  }
  beforeAttach?.(line);
  element.replaceChildren(line);
};
