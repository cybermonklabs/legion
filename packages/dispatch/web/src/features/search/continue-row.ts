import type { GoingConversation } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";

import { keptOfConversation } from "../going/history/continue";
import { conversationQuery, conversationsQuery } from "../going/history/conversations";
import { askOpenRun } from "../going/open-ask";
import { keepRun } from "../going/plan-card/run-store";
import type { OfferRow } from "./offer";

export const CONTINUE_OPTION_ID = "search-option-continue";

const RECENT_MS = 60 * 60 * 1000;

function newestRecent(
  items: readonly GoingConversation[] | null | undefined,
  now: number
): GoingConversation | undefined {
  let newest: GoingConversation | undefined;
  for (const item of items ?? []) {
    const at = Date.parse(item.at);
    if (now - at > RECENT_MS) continue;
    if (newest === undefined || at > Date.parse(newest.at)) newest = item;
  }
  return newest;
}

export function useContinueRow(shown: boolean, login: string | undefined): OfferRow | undefined {
  const asked = shown && login !== undefined;
  const listed = useQuery({ ...conversationsQuery(0), enabled: asked });
  const newest = asked ? newestRecent(listed.data?.items, Date.now()) : undefined;
  const read = useQuery({
    ...conversationQuery(newest?.id ?? ""),
    enabled: newest !== undefined,
  });
  const kept =
    newest === undefined || login === undefined || read.data?.id !== newest.id
      ? undefined
      : keptOfConversation(read.data, login);
  if (newest === undefined || kept === undefined) return undefined;
  return {
    id: CONTINUE_OPTION_ID,
    kind: "offer",
    label: `Continue: ${newest.title}`,
    select: () => {
      keepRun(kept);
      askOpenRun(kept.id, "bar");
    },
  };
}
