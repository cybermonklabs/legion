import type { ReactNode } from "react";
import type { Actor } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { CachedNaming } from "../refs/agent-registry";

/** `cache` keeps historical author labels passive; `live` also reads the session's current state. */
export type AgentNames = "live" | "cache";

function CachedAuthorText({ actor }: { actor: Actor }): ReactNode {
  return useAgentText(actor).author(actor);
}

/** An author's name from the registry the cache already holds, which starts no read: for a
 *  caller of the reply quote that sends no agents read when it draws
 *  (dispatch://INFRA-5702/spec#b-r-reads). */
export function CachedAuthor({ actor }: { actor: Actor }): ReactNode {
  return (
    <CachedNaming.Provider value={true}>
      <CachedAuthorText actor={actor} />
    </CachedNaming.Provider>
  );
}
