import { createContext, type ReactNode } from "react";

import type { MyReplyRow } from "../../api/types";
import type { InboxShow } from "../refs/routes";
import type { InboxDismissRow } from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow) => void;
  HeadControl: (props: { thread: MyReplyRow }) => ReactNode;
  pending: ReadonlySet<string>;
  show: InboxShow;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);
