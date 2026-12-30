import type { ReactNode } from "react";

import type { CommentWithTrees, Suggestion } from "../../api/types";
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
          // biome-ignore lint/plugin: a corner outside the scale; the shared design's migration replaces it
          className={`block rounded px-2 py-1 ${clampClass} ${suggestionRemovedBg} ${suggestionRemovedText}`}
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
        // biome-ignore lint/plugin: a corner outside the scale; the shared design's migration replaces it
        className={`block rounded px-2 py-1 ${clampClass} ${suggestionAddedBg} ${suggestionAddedText}`}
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

export function TurnSuggestion({ comment }: { comment: CommentWithTrees }): ReactNode {
  if (comment.suggestion === null) return null;
  return (
    <div className="mt-2 space-y-1 font-mono text-xs" data-inbox-thread-suggestion="">
      <SuggestionDiff clamp={false} quote={comment.anchor?.quote} suggestion={comment.suggestion} />
    </div>
  );
}
