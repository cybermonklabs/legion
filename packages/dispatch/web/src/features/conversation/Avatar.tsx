import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";

/** A turn's author badge: the initials of the author's name (`useAgentText().initials`: the
 *  name alone, never its `(for <owner>)` attribution) in a round (human) or square (session)
 *  tile. */
export function Avatar({ actor }: { actor: Actor }): ReactNode {
  const text = useAgentText(actor);
  return (
    <span
      aria-hidden="true"
      // The design's one mark: a 20 px tile, as the card's own avatar is
      // (`ask-body/ask-agent.tsx`), with 8 px after it, so a turn's words start on the 28 px
      // named indent the cards beside them stand on, where a 32 px tile set them 44 px into
      // the turn (the design's Part 5, 21.2 rules 1 and 5; the triage's item 53).
      className={`grid size-5 shrink-0 place-items-center text-xs font-semibold ${
        actor.kind === "session" ? "rounded-md" : "rounded-full"
      } ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`}
    >
      {text.initials(actor)}
    </span>
  );
}
