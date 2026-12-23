import { type ReactNode, useCallback, useRef, useState } from "react";

import { useOnWordsComplete } from "../features/refs/useOnWordsComplete";
import { InboxOpenTextBox } from "./InboxOpenTextBox";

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
  useOnWordsComplete(box, onComplete);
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

export function InboxOpenWordsBox({
  attributes,
  children,
  className,
  identifier,
  shows,
}: {
  attributes?: Readonly<Record<string, string | undefined>>;
  children: ReactNode;
  className: string;
  identifier: string;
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
