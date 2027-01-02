import type { ReactNode } from "react";
import type { AskText, AskTextRenderer, TextMarks } from "../ask-body/ask-text";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { RowText } from "../issue-page/RowText";

function DashboardAskText(text: AskText): ReactNode {
  return (
    <RowText
      markdown={text.markdown}
      source={text.source}
      tabStops
      tableKey={text.tableKey}
      tree={text.tree}
      variant={text.variant}
    />
  );
}

export const rowText: AskTextRenderer = (text) => <DashboardAskText {...text} />;

export const textMarks: TextMarks = { authorText, pageChrome };
