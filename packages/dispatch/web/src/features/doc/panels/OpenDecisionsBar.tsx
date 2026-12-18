import { type ReactNode, useEffect, useState } from "react";

import type { AskWithTrees } from "../../../api/types";
import { TruncatedText } from "../../../components/TruncatedText";
import { useTooltips } from "../../../components/tooltips";
import {
  linkHoverText,
  linkText,
  pageInkText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../../theme/shell-classes";
import { blockFragment } from "../../refs/block-reference";
import { PlainText } from "../../refs/plain-text";
import { WHOLE_TEXT } from "../../refs/task-comments";
import type { TextSource } from "../../refs/text-references";
import { CONTROL_ON_PAGE, countChipClass } from "./panel-classes";

export function OpenDecisionsBar({
  decisions,
  hidden = false,
  onFocusBlock,
  source,
}: {
  decisions: readonly Pick<AskWithTrees, "block_id" | "question" | "question_tree">[];
  hidden?: boolean;
  onFocusBlock(blockId: string): void;
  source: TextSource | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const [openDecisionIndex, setOpenDecisionIndex] = useState(0);
  const count = decisions.length;
  useEffect(() => {
    setOpenDecisionIndex((current) => Math.min(current, Math.max(count - 1, 0)));
  }, [count]);
  const openDecision = decisions[Math.min(openDecisionIndex, count - 1)];
  if (hidden || openDecision === undefined) return null;
  const countChip = countChipClass(tooltips);
  return (
    <nav
      aria-label="Open decisions"
      className={`flex min-h-11 items-center gap-2 ${tooltips ? "md:h-7 md:min-h-0" : "md:min-h-7"}`}
    >
      <span
        className={`inline-flex h-6 shrink-0 items-center rounded-full px-2 text-xs font-semibold ${countChip}`}
      >
        {count === 1 ? "1 open decision" : `${count} open decisions`}
      </span>
      {/* A link's words and its `title` hold no markup, so the question is read as its plain
          words: the reading list's `document-open-decision` (`DISPATCH_READING_SURFACES`).
          The question is an ask block of this document, so a `#id` in it names a question
          of this document. */}
      <PlainText
        taskComments={WHOLE_TEXT}
        markdown={openDecision.question}
        source={source}
        surface="document-open-decision"
        tree={openDecision.question_tree}
      >
        {(question) => (
          <a
            // The question keeps its 90ch measure by design, while the document's own text below
            // takes the column's whole width.
            className={`block min-w-0 max-w-[90ch] ${tooltips ? "truncate" : "break-words"} text-sm font-medium underline ${tooltips ? `${linkText} ${linkHoverText}` : pageInkText}`}
            data-open-decision-link=""
            href={blockFragment(openDecision.block_id ?? "")}
            onClick={(event) => {
              event.preventDefault();
              const blockID = openDecision.block_id;
              if (blockID === undefined || blockID === null) {
                return;
              }
              window.location.hash = blockFragment(blockID);
              onFocusBlock(blockID);
            }}
            // Until the engine has answered, the question as written, so the link is never
            // left with no words: the reading list's `document-open-decision`.
            title={tooltips ? (question ?? openDecision.question) : undefined}
          >
            {tooltips ? (
              // The same load state: the reading list's `document-open-decision`.
              <TruncatedText>{question ?? openDecision.question}</TruncatedText>
            ) : (
              // The same, uncut: the reading list's `document-open-decision`.
              (question ?? openDecision.question)
            )}
          </a>
        )}
      </PlainText>
      {count > 1 ? (
        <button
          aria-label="Next open decision"
          className={`ml-auto flex min-h-11 min-w-11 items-center justify-center rounded-full md:min-h-7 md:min-w-7 ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText}` : CONTROL_ON_PAGE}`}
          onClick={() => setOpenDecisionIndex((current) => (current + 1) % count)}
          type="button"
        >
          <svg aria-hidden="true" className="h-3 w-3" fill="none" viewBox="0 0 16 16">
            <path d="m6 3 5 5-5 5" stroke="currentColor" strokeWidth="1.5" />
          </svg>
        </button>
      ) : null}
    </nav>
  );
}
