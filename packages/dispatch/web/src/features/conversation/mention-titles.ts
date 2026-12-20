import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { useLayoutEffect, useState } from "react";

import type { CommentWithTrees } from "../../api/types";
import { EMPTY_READING, storedTextChoice } from "../refs/display-reading";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownRendering,
  renderWithEngine,
} from "../refs/markdown-engine";
import { nodeRouteFromHref } from "../refs/routes";

/** The titles the stored text put in session mentions. Read the same grouped link words and
 *  formatting as the renderer, not Markdown syntax or a cached registry title. A link's text
 *  nodes occupy `words.length` document positions, so the next part of that link is not read
 *  again as a new mention where its author formatted only part of its words. */
function storedMentionTitles(
  parsed: MarkdownRendering["parsed"]
): ReadonlyMap<string, string> | undefined {
  if (parsed === undefined) return undefined;
  const titles = new Map<string, string>();
  let readTo = 0;
  parsed.descendants((node, position, parent, index) => {
    if (position < readTo || node.type.spec.code === true) return false;
    const link = linkMarkOf(node);
    const href = link?.attrs.href;
    if (link === undefined || typeof href !== "string" || parent === null) return;
    const written = linkWordsAt(parent, index, link);
    readTo = position + written.words.length;
    const route = nodeRouteFromHref(href);
    if (route?.kind !== "agent-session" || !isMentionWords(written.words, written.formatting))
      return;
    const title = written.words.slice(MENTION_SIGN.length).trim();
    if (title !== "" && !titles.has(route.session)) titles.set(route.session, title);
  });
  return titles.size === 0 ? undefined : titles;
}

/** The titles `comment`'s stored text puts in its session mentions (`storedMentionTitles`), read
 *  from the tree or the Markdown the reading module chooses (`storedTextChoice`) through the
 *  renderer's own engine. Undefined for a text with no mention, until the engine has answered,
 *  and while a long body waits for the worker. */
export function useStoredMentionTitles(
  comment: Pick<CommentWithTrees, "body" | "body_tree">
): ReadonlyMap<string, string> | undefined {
  const [mentionTitles, setMentionTitles] = useState<ReadonlyMap<string, string>>();
  useLayoutEffect(() => {
    const choice = storedTextChoice(comment.body, comment.body_tree);
    // An empty text holds no mention, so it loads no engine and reads no title.
    if ("none" in choice || ("tree" in choice && choice.tree === EMPTY_READING)) {
      setMentionTitles(undefined);
      return;
    }
    return renderWithEngine(
      "markdown" in choice ? choice.markdown : comment.body,
      "tree" in choice ? choice.tree : undefined,
      "space",
      "text",
      ({ parsed, pending }) => {
        setMentionTitles(pending ? undefined : storedMentionTitles(parsed));
      }
    );
  }, [comment.body, comment.body_tree]);
  return mentionTitles;
}
