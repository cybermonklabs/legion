import type { Actor } from "@legion/contracts";
import type { ReactNode } from "react";
import { useAgentText } from "../refs/AgentName";
import { CachedNaming } from "../refs/agent-registry";

export type AgentNames = "live" | "cache";

function CachedAuthorText({ actor }: { actor: Actor }): ReactNode {
  return useAgentText(actor).author(actor);
}

export function CachedAuthor({ actor }: { actor: Actor }): ReactNode {
  return (
    <CachedNaming.Provider value={true}>
      <CachedAuthorText actor={actor} />
    </CachedNaming.Provider>
  );
}
