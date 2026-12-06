import type { ReactNode } from "react";
import type { Actor } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { CachedNaming } from "../refs/agent-registry";

/**
 * How a part names an agent. `live`, on today's surfaces and in the Inbox, draws `AgentName`, as
 * `main` does: its session form reads the live agent registry, which starts the agents poll.
 * `cache` names the agent from the registry the cache already holds (`useAgentText` inside
 * `CachedNaming`), and starts no read, for a caller that sends no agents read when it draws
 * (dispatch://INFRA-5702/spec#b-r-reads).
 */
export type AgentNames = "live" | "cache";

/** The lookup inside `CachedNaming`, so the author's text never counts as a live names reader. */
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
