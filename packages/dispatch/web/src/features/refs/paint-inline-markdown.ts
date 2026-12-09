import type { Fragment } from "@legion/proof-editor/display";
import { drawnInline, taskCommentWalk } from "./task-comments";
import type { PaintMarkdown } from "./useRenderedMarkdown";

/** Plain runs can share one text node without losing any inline marks. */
function unmarkedText(content: Fragment): string | undefined {
  let text = "";
  for (let child = 0; child < content.childCount; child += 1) {
    const inline = content.child(child);
    if (!inline.isText || inline.marks.length > 0) return undefined;
    text += inline.text ?? "";
  }
  return text;
}

/** Both compact readers keep every block's marks. Code remains literal, never linkifiable.
 * Coalesce plain runs so a long list does not create thousands of nodes for a short preview.
 * A task form's comment draws as nothing (`./task-comments.ts`): each textblock's content is read
 * at the place it stands, before it is serialized apart from its item, and the task form's
 * paragraph then draws as an empty one does, with no space and no words. */
export const paintInlineMarkdown: PaintMarkdown = (element, parsed, serializer, taskComments) => {
  element.replaceChildren();
  const walk = taskCommentWalk(taskComments);
  let first = true;
  let plain = "";
  const putThePlainWordsIn = (): void => {
    if (plain !== "") {
      element.appendChild(document.createTextNode(plain));
      plain = "";
    }
  };
  parsed.descendants((node, _position, parent, index) => {
    if (!node.isTextblock) return true;
    const content = drawnInline(walk, node, parent, index);
    if (content.size === 0) return false;
    if (!first) plain += " ";
    first = false;
    const isCode = node.type.spec.code === true;
    const words = isCode ? undefined : unmarkedText(content);
    if (words !== undefined) {
      plain += words;
      return false;
    }
    putThePlainWordsIn();
    const drawn = serializer.serializeFragment(content);
    if (isCode) {
      const code = document.createElement("code");
      const language = node.attrs.language;
      if (typeof language === "string" && language.length > 0) code.dataset.language = language;
      code.appendChild(drawn);
      element.appendChild(code);
    } else {
      element.appendChild(drawn);
    }
    return false;
  });
  putThePlainWordsIn();
  for (const br of element.querySelectorAll("br")) {
    br.replaceWith(document.createTextNode(" "));
  }
};
