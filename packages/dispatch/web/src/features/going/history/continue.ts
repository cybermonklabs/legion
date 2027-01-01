import type { GoingConversationRead } from "@legion/contracts/dispatch-api-v2";

import type { KeptRun } from "../plan-card/run-store";

export function keptOfConversation(
  conversation: GoingConversationRead,
  login: string
): KeptRun | undefined {
  const turns = conversation.turns ?? [];
  const newest = turns.at(-1);
  if (newest === undefined) return undefined;
  // The newest turn's place, never the first one's: null when it had none, or when Dispatch hides
  // it because the person can no longer read it.
  const context = conversation.latest_context;
  return {
    draft: "",
    earlier: turns.slice(0, -1).map((turn) => turn.id),
    id: newest.id,
    login,
    place:
      context === null
        ? undefined
        : {
            context: {
              block: context.block,
              blocks: [],
              issue: context.issue,
              issues: [],
              path: context.path,
              project: context.project,
              selection: "",
              session: "",
            },
            scope: undefined,
          },
    typed: newest.words,
  };
}
