import { PersonAvatar, type PersonAvatarProps } from "@legion/design/forms";
import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { useAgentText } from "../refs/AgentName";

export function Avatar({
  actor,
  size = "medium",
}: {
  actor: Actor;
  size?: PersonAvatarProps["size"];
}): ReactNode {
  const tooltips = useTooltips();
  const text = useAgentText(actor);
  const agent = actor.kind === "session";
  const unnamed = agent && text.label(actor).startsWith("session:");
  return (
    <PersonAvatar
      size={size}
      solid={!tooltips}
      value={{
        kind: agent ? "agent" : "person",
        ...(unnamed ? {} : { initials: text.initials(actor) }),
      }}
    />
  );
}
