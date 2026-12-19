import type { Actor } from "../../api/types";
import { useAgentText } from "./AgentName";

/** Names only the actors selected by a display projection, through the display's naming rule. */
export function AgentNameReads({
  actors,
}: {
  readonly actors: readonly (Actor | undefined)[];
}): null {
  const source = actors.map((actor) => `${actor?.kind ?? ""}:${actor?.id ?? ""}`).join("\n");
  const text = useAgentText(source);
  for (const actor of actors) text.author(actor);
  return null;
}
