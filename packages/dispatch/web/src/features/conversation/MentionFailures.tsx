import type { CommentDelivery } from "@legion/contracts";
import { type ReactNode, useMemo } from "react";
import { useAgentText } from "../refs/AgentName";
import { addressNames } from "../refs/agent-registry";
import { CommentDeliveryList, type MentionedPost, useMentionRetry } from "./CommentDeliveryList";
import { commentDeliveries, failedMentions } from "./delivery";
import { TabAgents, TabValuesContext, useTabValuesStore } from "./tab-values";

export function MentionFailures({
  attempts,
  fit,
  onAnswer,
  post,
}: {
  readonly attempts: readonly CommentDelivery[];
  readonly fit?: "whole" | "line";
  readonly onAnswer: (answer: CommentDelivery | null) => void;
  readonly post: MentionedPost;
}): ReactNode {
  const failed = useMemo(() => commentDeliveries(failedMentions(attempts)), [attempts]);
  const targets = useMemo(() => addressNames(failed.map(({ target }) => target)), [failed]);
  const agents = useTabValuesStore(undefined, targets);
  const retry = useMentionRetry(useAgentText(post), onAnswer);
  return failed.length === 0 ? null : (
    <TabValuesContext.Provider value={agents}>
      <TabAgents deliveryTargets={targets} store={agents} visible />
      <CommentDeliveryList
        comment={post}
        deleted={null}
        deliveries={failed}
        fit={fit}
        onRetry={retry.press}
        retrying={retry.retrying}
      />
    </TabValuesContext.Provider>
  );
}
