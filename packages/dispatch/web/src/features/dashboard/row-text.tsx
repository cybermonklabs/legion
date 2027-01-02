import type { AskTextRenderer, TextMarks } from "../ask-body/ask-text";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { RowText } from "../issue-page/RowText";

export const rowText: AskTextRenderer = (text) => (
  <RowText
    markdown={text.markdown}
    source={text.source}
    tableKey={text.tableKey}
    tabStops
    tree={text.tree}
  />
);

export const textMarks: TextMarks = { authorText, pageChrome };
