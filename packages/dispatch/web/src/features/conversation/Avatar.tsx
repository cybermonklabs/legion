import type { Actor } from "@legion/contracts";
import type { ReactNode } from "react";
import { surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";

export function Avatar({ actor }: { actor: Actor }): ReactNode {
  const text = useAgentText(actor);
  return (
    <span
      aria-hidden="true"
      className={`grid h-8 w-8 shrink-0 place-content-center place-items-center overflow-hidden text-xs font-semibold whitespace-nowrap ${
        actor.kind === "session" ? "rounded-md" : "rounded-full"
      } ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`}
    >
      {text.initials(actor)}
    </span>
  );
}
