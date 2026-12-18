import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { drawnTree } from "./task-comments";
import { inlineDisplayFormula, type PaintMarkdown } from "./useRenderedMarkdown";

/** Plain runs can share one text node without losing any inline marks. */
function unmarkedText(node: ProseMirrorNode): string | undefined {
  let text = "";
  for (let child = 0; child < node.content.childCount; child += 1) {
    const inline = node.content.child(child);
    if (!inline.isText || inline.marks.length > 0) return undefined;
    text += inline.text ?? "";
  }
  return text;
}

/** Both compact readers keep every block's marks. Code remains literal, never linkifiable.
 * A display formula is drawn in display mode and laid in the run of words around it
 * (`inlineDisplayFormula`).
 * Coalesce plain runs so a long list does not create thousands of nodes for a short preview.
 * The tree `drawnTree` answers hides only the comments its scope names before any fragment is
 * serialized apart from its item. The line is built detached, so `beforeAttach` sees it before it
 * reaches the page. */
export const paintInlineMarkdown: PaintMarkdown = (
  element,
  parsed,
  serializer,
  taskComments,
  beforeAttach
) => {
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
    if (node.type.name === "math_block") {
      putThePlainWordsIn();
      element.appendChild(inlineDisplayFormula(node, serializer));
      return false;
    }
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
