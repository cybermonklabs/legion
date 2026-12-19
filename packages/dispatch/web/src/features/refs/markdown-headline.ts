import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { useLayoutEffect, useState } from "react";

import type { DisplayTree } from "../../api/types";
import { EMPTY_READING, storedTextChoice } from "./display-reading";
import {
  drawWithEngine,
  headlineOf,
  type MarkdownHeadline,
  NO_REFERENCE_NAMING,
  type ReferenceNaming,
  renderWithEngine,
} from "./markdown-engine";
import type { TaskCommentScope } from "./task-comments";

/** Constant headline for an empty stored text (`""`), returned without loading or parsing. */
const EMPTY_HEADLINE: MarkdownHeadline = Object.freeze({
  addresses: [],
  cut: false,
  named: [],
  questions: false,
  text: "",
});

/** Whether two lists of references are the same, in the same order. */
function sameReferences(one: readonly string[], other: readonly string[]): boolean {
  return one.length === other.length && one.every((reference, at) => other[at] === reference);
}

/** Whether two headlines read the same: the same words, cut alike, from the same references,
 *  named alike. */
function sameHeadline(
  one: MarkdownHeadline | undefined,
  other: MarkdownHeadline | undefined
): boolean {
  if (one === undefined || other === undefined) return one === other;
  return (
    one.text === other.text &&
    one.cut === other.cut &&
    one.questions === other.questions &&
    sameReferences(one.addresses, other.addresses) &&
    sameReferences(one.named, other.named)
  );
}

/**
 * A stored text projected to one line of plain words and cut to `max` characters, for a place
 * that can hold only a string: a reference link's text, a card's title, a hover tooltip, an
 * `aria-label`. The words are `tree`'s, drawn from the reading Go made of that text, so nothing
 * on this page parses markdown for a stored text. Formatting goes (a link's own styling is the
 * formatting there) and no syntax stays: `**Blocking:** the deploy` reads `Blocking: the
 * deploy`, a code span keeps its words, every reference reads as a rendered body draws it, by
 * the facts `naming` holds (`nameReferences`, `linkDrawn`), and the cut happens on the projected
 * text, so it never splits a mark (nor a character outside the Basic Multilingual Plane).
 * Blocks and hard breaks become single spaces. `cut` says whether the text was cut, which an
 * ellipsis the author typed cannot fake.
 *
 * The choice between `tree` and `markdown` is `storedTextChoice`'s (`display-reading.ts`): a
 * tree that holds a `content` array is drawn (`drawWithEngine`), whether or not `markdown` is
 * given; `markdown` given as `""` with no such tree is the empty headline, with no engine loaded
 * and nothing parsed; and `markdown` absent with no such tree is no headline at all. Any other
 * `markdown` is for a text that carries no tree to take the words from. That is the three texts
 * Dispatch does not store — a refused broadcast send's row names its own text on hover
 * (`BroadcastSends.tsx`) — and it is also a stored text whose answer carries no tree: a caller
 * that did not ask for one, or a pod of the build before the server sent one (the header of
 * `display-reading.ts`). This hook parses it itself, with the engine (`renderWithEngine`), as a
 * body (`rawHtml: "text"`), so a title made from one holding the `<!-- legion: … -->` footer
 * reads the words before it and nothing of the comment, and other raw HTML reads as the
 * characters the body itself shows.
 *
 * `naming` is what a caller has resolved for the references the last projection answered; a
 * caller that leaves it out reads every reference as written. A title drawn over one record's
 * text reads none of them, since a name inside a name resolves nothing, and says so
 * (`ReferenceNaming.readsNone`, `useReferenceTarget`): a `dispatch://` reference reads there as
 * its short form, and every other one as written.
 *
 * `firstLine` projects the text's first line alone (`firstLineOf` of `markdown-engine.ts`): the
 * first line of the projection that holds any words - of a paragraph, a heading, a list item, a
 * code block, a table's whole row, or a block of HTML, which reads as its own first line's
 * literal characters (`<details>`) - the lines before it that hold none - an image alone, a
 * break - passed over, for a place that shows the opening line of a text and no more of it. A
 * text read from `markdown` is parsed with its soft breaks kept as line breaks for this reading,
 * so a paragraph's first line is the line its author wrote; a tree's soft break is whatever Go's
 * reading made of it, a space, so only a hard break ends that line. `cut` still says only
 * whether the projected words were cut to `max`, and `addresses` holds only the line's own.
 *
 * `taskComments` says which `<!-- -->` nodes of `tree` are the task form's comment, which the
 * line reads as nothing (`TaskCommentScope`): `WHOLE_TEXT` for a complete stored text and the
 * producer's cut scope for a tree or text cut out of one.
 *
 * `undefined` where neither is given, until the engine has answered (one pre-paint commit once
 * it is loaded on the page, and for a parsed body until the worker's answer lands), and for a
 * tree the schema refuses or an engine that cannot load: the surfaces that show a headline
 * show their own words in its place.
 */
export function useMarkdownHeadline(
  tree: DisplayTree | undefined,
  max: number,
  taskComments: TaskCommentScope,
  markdown?: string,
  naming: ReferenceNaming = NO_REFERENCE_NAMING,
  firstLine = false
): MarkdownHeadline | undefined {
  const [headline, setHeadline] = useState<MarkdownHeadline | undefined>(() => {
    const choice = storedTextChoice(markdown, tree);
    return "tree" in choice && choice.tree === EMPTY_READING ? EMPTY_HEADLINE : undefined;
  });
  useLayoutEffect(() => {
    const choice = storedTextChoice(markdown, tree);
    if ("none" in choice) {
      setHeadline(undefined);
      return;
    }
    if ("tree" in choice && choice.tree === EMPTY_READING) {
      setHeadline((current) => (sameHeadline(current, EMPTY_HEADLINE) ? current : EMPTY_HEADLINE));
      return;
    }
    const fit = (document: ProseMirrorNode | undefined): void => {
      const next =
        document === undefined
          ? undefined
          : headlineOf(document, max, naming, firstLine, taskComments);
      // A projection again over facts that change nothing of the line - a name read for a
      // reference it does not hold, a lookup made anew - keeps the headline in hand, so its
      // caller draws nothing again.
      setHeadline((current) => (sameHeadline(current, next) ? current : next));
    };
    if ("tree" in choice) {
      return drawWithEngine(choice.tree, fit);
    }
    return renderWithEngine(
      choice.markdown,
      undefined,
      firstLine ? "line" : "space",
      "text",
      ({ parsed, pending }) => {
        // A long body's headline waits for the worker rather than reading as its own source,
        // and the headline left in place would be the one a frame before it produced.
        fit(pending ? undefined : parsed);
      }
    );
  }, [firstLine, markdown, max, naming, taskComments, tree]);
  return headline;
}
