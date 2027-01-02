import { createContext, useContext } from "react";

export type ReplyPlace = "history" | "tree";

export interface TreeReply {
  readonly placeOf: (comment: string) => ReplyPlace | undefined;
  readonly replyTo: (comment: string) => void;
}

export type TreeReplyRead = (issueKey: string) => TreeReply | undefined;

export const TreeReplyReach = createContext<TreeReplyRead | undefined>(undefined);

function noTreeReply(): undefined {
  return undefined;
}

export function useTreeReply(issueKey: string): TreeReply | undefined {
  const useRead = useContext(TreeReplyReach) ?? noTreeReply;
  return useRead(issueKey);
}
