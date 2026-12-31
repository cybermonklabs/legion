import type { AgentMessageList } from "./AgentMessageList";

export interface MessageListParts {
  readonly AgentMessageList: typeof AgentMessageList;
}

export const importMessageList = (): Promise<MessageListParts> => import("./AgentMessageList");
