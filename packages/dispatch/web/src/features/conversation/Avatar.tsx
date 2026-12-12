import type { ReactNode } from "react";
import type { Actor } from "../../api/types";
import { useAgentText } from "../refs/AgentName";

/** A turn's author badge: the initials of the author's name (`useAgentText().initials`: the
 *  name alone, never its `(for <owner>)` attribution) in a round (human) or square (session)
 *  tile. */
export function Avatar({ actor }: { actor: Actor }): ReactNode {
  const text = useAgentText();
  return (
    <span
      aria-hidden="true"
      className={`grid size-8 shrink-0 place-items-center type-meta bg-surface-hover text-text-muted ${
        actor.kind === "session" ? "rounded-control" : "rounded-full"
      }`}
    >
      {text.initials(actor)}
    </span>
  );
}
