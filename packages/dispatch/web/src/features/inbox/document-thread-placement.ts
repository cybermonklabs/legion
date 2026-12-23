import { createContext } from "react";

export interface DocumentThreadPlacement {
  readonly opened: (threadId: string, firstUnread: HTMLElement | null) => void;
  readonly failed: (threadId: string) => void;
  readonly reading: (threadId: string) => () => void;
}

export const DocumentThreadPlacementContext = createContext<DocumentThreadPlacement | undefined>(
  undefined
);
