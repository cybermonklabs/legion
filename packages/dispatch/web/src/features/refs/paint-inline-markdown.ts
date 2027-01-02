import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { drawAgentTimestamps, holdsAgentTimestamp } from "./agent-timestamps";
import type { MarkdownEngine } from "./markdown-engine";
import { drawnTree, type TaskCommentScope } from "./task-comments";
import type { BeforeMarkdownAttach, PaintMarkdown } from "./useRenderedMarkdown";

function unmarkedText(node: ProseMirrorNode): string | undefined {
  let text = "";
  for (let child = 0; child < node.content.childCount; child += 1) {
    const inline = node.content.child(child);
    if (!inline.isText || inline.marks.length > 0) return undefined;
    text += inline.text ?? "";
  }
  return text;
}

function drawInlineMarkdown(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  { serializer }: Pick<MarkdownEngine, "serializer">,
  taskComments: TaskCommentScope,
  beforeAttach: BeforeMarkdownAttach | undefined,
  localizeTimestamps: boolean
): void {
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
    if (words !== undefined && !(localizeTimestamps && holdsAgentTimestamp(words))) {
      plain += words;
      return false;
    }
    putThePlainWordsIn();
    const content =
      words === undefined
        ? serializer.serializeFragment(node.content)
        : document.createDocumentFragment();
    if (words !== undefined) content.append(words);
    if (isCode) {
      const code = document.createElement("code");
      const language = node.attrs.language;
      if (typeof language === "string" && language.length > 0) code.dataset.language = language;
      code.appendChild(content);
      line.appendChild(code);
    } else {
      if (localizeTimestamps) drawAgentTimestamps(content);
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
}

export const paintInlineMarkdown: PaintMarkdown = (
  element,
  parsed,
  engine,
  taskComments,
  beforeAttach
) => drawInlineMarkdown(element, parsed, engine, taskComments, beforeAttach, false);

export const paintAgentInlineMarkdown: PaintMarkdown = (
  element,
  parsed,
  engine,
  taskComments,
  beforeAttach
) => drawInlineMarkdown(element, parsed, engine, taskComments, beforeAttach, true);
