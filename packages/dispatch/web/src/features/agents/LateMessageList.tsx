import { type ComponentProps, type ReactNode, useEffect, useState } from "react";

import { QueryError } from "../../components/QueryError";
import type { MessageListParts } from "./message-list-loader";
import { loadMessageList, useMessageList } from "./message-list-store";
import { CONVERSATION_NOT_LOADED } from "./unread";

export function LateMessageList(
  props: ComponentProps<MessageListParts["AgentMessageList"]>
): ReactNode {
  const parts = useMessageList();
  const [load, setLoad] = useState<"first" | "failed" | "again">("first");
  useEffect(() => {
    if (parts !== undefined || load === "failed") return;
    let drawn = true;
    loadMessageList().catch(() => {
      if (drawn) setLoad("failed");
    });
    return () => {
      drawn = false;
    };
  }, [load, parts]);
  if (parts !== undefined) return <parts.AgentMessageList {...props} />;
  return load === "first" ? null : (
    <div className="mt-3">
      <QueryError
        message={CONVERSATION_NOT_LOADED}
        onRetry={() => setLoad("again")}
        retrying={load === "again"}
      />
    </div>
  );
}
