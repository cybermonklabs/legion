import type { CommentWithTrees, Suggestion } from "@legion/contracts";
import type { ReactNode } from "react";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import {
  suggestionAddedBg,
  suggestionAddedText,
  suggestionRemovedBg,
  suggestionRemovedText,
} from "../../theme/classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";

export function SuggestionDiff({
  clamp,
  firstText = false,
  quote,
  suggestion,
}: {
  clamp: boolean;
  firstText?: boolean;
  quote: string | undefined;
  suggestion: Suggestion;
}): ReactNode {
  const clampClass = clamp ? "line-clamp-2" : "";
  const { elementtiming } = useTurnFirstScreen();
  const mark = firstText ? elementtiming : undefined;
  const quoteMark = mark !== undefined && quote?.trim() ? mark : undefined;
  return (
    <ReferenceHostIs host="diff">
      {quote === undefined ? null : (
        <del
          className={`block rounded-md px-2 py-1 ${clampClass} ${suggestionRemovedBg} ${suggestionRemovedText}`}
          {...{ elementtiming: quoteMark }}
        >
          <MarkdownBody
            markdown={quote}
            surface="margin-suggestion-diff"
            taskComments={EMPTY_CUT}
            variant="inline"
          />
        </del>
      )}
      <ins
        className={`block rounded-md px-2 py-1 ${clampClass} ${suggestionAddedBg} ${suggestionAddedText}`}
        {...{ elementtiming: quoteMark === undefined ? mark : undefined }}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={suggestion.replace_with}
          surface="margin-suggestion-diff"
          variant="inline"
        />
      </ins>
    </ReferenceHostIs>
  );
}

export function TurnSuggestion({
  className = "",
  comment,
}: {
  className?: string;
  comment: CommentWithTrees;
}): ReactNode {
  if (comment.suggestion === null) return null;
  return (
    <div className={`space-y-1 font-mono text-xs ${className}`} data-inbox-thread-suggestion="">
      <SuggestionDiff clamp={false} quote={comment.anchor?.quote} suggestion={comment.suggestion} />
    </div>
  );
}
