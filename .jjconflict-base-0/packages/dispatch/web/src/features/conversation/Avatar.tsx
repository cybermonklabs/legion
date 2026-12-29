import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";

export function Avatar({ actor }: { actor: Actor }): ReactNode {
  const text = useAgentText(actor);
  return (
    <span
      aria-hidden="true"
      className={`grid h-8 w-8 shrink-0 place-items-center text-xs font-semibold ${
        actor.kind === "session" ? "rounded-md" : "rounded-full"
      } ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`}
    >
      {text.initials(actor)}
    </span>
  );
}
