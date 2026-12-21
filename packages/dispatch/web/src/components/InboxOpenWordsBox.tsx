import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { InboxOpenTextBox } from "./InboxOpenTextBox";

/** Whether the words in `box` stand as they will be shown: some are drawn, none is still
 *  formatting, and none is the literal text a body shows while it parses (`data-markdown-source`),
 *  whose formatting replaces it before the body says it is no longer pending. */
function wordsComplete(box: HTMLElement): boolean {
  return (
    box.textContent !== "" &&
    box.querySelector("[data-markdown-pending], [data-markdown-source]") === null
  );
}

/** One element of the box, for the words it was built with. Once they stand complete,
 *  `onComplete` asks for a box of its own around them. It is asked in a commit of its own in the
 *  mutation's microtask, so the new box stands before the browser paints, and no frame shows the
 *  complete words in the box drawn without them. */
function WordsBox({
  attributes,
  children,
  className,
  identifier,
  onComplete,
}: {
  attributes?: Readonly<Record<string, string | undefined>>;
  children: ReactNode;
  className: string;
  identifier: string;
  onComplete: () => void;
}): ReactNode {
  const box = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null || wordsComplete(element)) return;
    const watch = new MutationObserver(() => {
      if (!wordsComplete(element)) return;
      watch.disconnect();
      flushSync(onComplete);
    });
    watch.observe(element, {
      attributeFilter: ["data-markdown-pending"],
      characterData: true,
      childList: true,
      subtree: true,
    });
    return () => watch.disconnect();
  }, [onComplete]);
  return (
    <InboxOpenTextBox
      attributes={attributes}
      className={className}
      identifier={identifier}
      ref={box}
    >
      {children}
    </InboxOpenTextBox>
  );
}

/**
 * The text box (`InboxOpenTextBox`) around words its owner draws through a Markdown renderer
 * inside an Inbox result: an option's label and description, a resolved ask's reason. The words
 * can come after the box was drawn: a stored text's engine still loading draws nothing, and a
 * long one shows its literal text while it parses. So the box is built again for each identifier,
 * each text it `shows`, and once more where its words come after it was drawn, and Chromium times
 * the paint of the words as they stand.
 */
export function InboxOpenWordsBox({
  attributes,
  children,
  className,
  identifier,
  shows,
}: {
  /** The box's further attributes, as `InboxOpenTextBox` sets them. */
  attributes?: Readonly<Record<string, string | undefined>>;
  children: ReactNode;
  className: string;
  identifier: string;
  /** The texts the words are drawn from. */
  shows: readonly string[];
}): ReactNode {
  const [completed, setCompleted] = useState(0);
  const complete = useCallback(() => setCompleted((count) => count + 1), []);
  return (
    <WordsBox
      attributes={attributes}
      className={className}
      identifier={identifier}
      key={[identifier, ...shows, completed].join("\0")}
      onComplete={complete}
    >
      {children}
    </WordsBox>
  );
}
