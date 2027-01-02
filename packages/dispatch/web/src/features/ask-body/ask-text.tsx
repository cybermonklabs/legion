import type { DisplayTree } from "@legion/contracts";
import { memo, type ReactNode } from "react";
import { usePaintMark } from "../../components/list/paint-mark";
import type { PageWords } from "../../components/tooltips";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";

export type AskTextSurface =
  | "answered-ask"
  | "ask-answer-history"
  | "ask-card-question"
  | "ask-edit-history"
  | "ask-option-text"
  | "earlier-chosen-option"
  | "resolved-ask";

export interface AskText {
  readonly inheritBlockProse?: boolean;
  readonly keepsPlace?: boolean;
  readonly markdown: string;
  readonly onCurrentRendered?: () => void;
  readonly pictures?: "framed" | undefined;
  readonly source?: TextSource;
  readonly surface: AskTextSurface;
  readonly tableKey?: string | undefined;
  readonly tree?: DisplayTree;
  readonly variant?: "block" | "inline";
}

export type AskTextRenderer = (text: AskText) => ReactNode;

export function askAnswerTableKey(id: string): string {
  return `ask:${id}:answer`;
}

function DrawAskText(text: AskText): ReactNode {
  const mark = usePaintMark();
  switch (text.surface) {
    case "answered-ask":
      return (
        <MarkdownBody
          {...text}
          elementTiming={mark}
          surface="answered-ask"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      );
    case "ask-answer-history":
      return (
        <MarkdownBody {...text} surface="ask-answer-history" taskComments={WHOLE_TEXT} wholeText />
      );
    case "ask-card-question":
      return (
        <MarkdownBody
          {...text}
          elementTiming={mark}
          surface="ask-card-question"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      );
    case "ask-edit-history":
      return (
        <MarkdownBody {...text} surface="ask-edit-history" taskComments={WHOLE_TEXT} wholeText />
      );
    case "ask-option-text":
      return (
        <MarkdownBody {...text} surface="ask-option-text" taskComments={WHOLE_TEXT} wholeText />
      );
    case "earlier-chosen-option":
      return (
        <MarkdownBody
          {...text}
          surface="earlier-chosen-option"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      );
    case "resolved-ask":
      return (
        <MarkdownBody
          {...text}
          elementTiming={mark}
          surface="resolved-ask"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      );
  }
}

const StableAskText = memo(
  DrawAskText,
  (before, after) =>
    before.inheritBlockProse === after.inheritBlockProse &&
    before.keepsPlace === after.keepsPlace &&
    before.markdown === after.markdown &&
    before.onCurrentRendered === after.onCurrentRendered &&
    before.tree === after.tree &&
    before.pictures === after.pictures &&
    before.surface === after.surface &&
    before.tableKey === after.tableKey &&
    before.variant === after.variant &&
    before.source?.kind === after.source?.kind &&
    before.source?.id === after.source?.id &&
    before.source?.issue === after.source?.issue &&
    before.source?.document === after.source?.document
);

export const markdownText: AskTextRenderer = (text) => <StableAskText {...text} />;

export type TextMarks = Pick<PageWords, "authorText" | "pageChrome">;

export type AskPalette = "main" | "page";

export function authored(marks: TextMarks | undefined, value: ReactNode): ReactNode {
  return marks === undefined ? value : <span {...marks.authorText}>{value}</span>;
}

export function ownWords(marks: TextMarks | undefined, words: ReactNode): ReactNode {
  return marks === undefined ? words : <span {...marks.pageChrome}>{words}</span>;
}

export function ownPart(marks: TextMarks | undefined, part: ReactNode): ReactNode {
  return marks === undefined ? (
    part
  ) : (
    <span className="contents" {...marks.pageChrome}>
      {part}
    </span>
  );
}
