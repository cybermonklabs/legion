import type { ReactNode } from "react";

export interface ApprovalFootPress {
  readonly held: boolean;
  readonly note: () => string;
  readonly onRefusedPress: () => void;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
  readonly versionHeld: boolean;
}

export interface AskPlaces {
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  readonly approvalState?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card places after the question
  readonly documentPanel?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the tabs, the version and the document of an approval, which the Inbox draws and the card places below the conversation
  readonly documents?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: Approve and Request changes, which the Inbox draws and the card holds at its foot
  readonly approvalFoot?: (foot: ApprovalFootPress) => ReactNode;
}
