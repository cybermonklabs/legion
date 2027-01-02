import { type AskTextRenderer, markdownText, type TextMarks } from "../ask-body/ask-text";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { RowText } from "../issue-page/RowText";

export const rowText: AskTextRenderer = (text) =>
  text.surface === "earlier-chosen-option" ? (
    markdownText(text)
  ) : (
    <RowText markdown={text.markdown} source={text.source} tabStops tree={text.tree} />
  );

export const textMarks: TextMarks = { authorText, pageChrome };
