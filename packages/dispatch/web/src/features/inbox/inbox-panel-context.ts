import { createContext, type RefObject } from "react";

export const InboxPanelContainer = createContext<RefObject<HTMLDivElement | null> | undefined>(
  undefined
);

export const INBOX_PANEL_SCROLL =
  "max-h-[max(0px,calc(var(--available-height)_-_10px))] overflow-y-auto";
