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
  const name = useAgentText(actor).name(actor);
  return (
    <PersonAvatar
      size={size}
      solid={!tooltips}
      value={{
        kind: actor.kind === "session" ? "agent" : "person",
        ...(name === undefined ? {} : { name }),
      }}
    />
  );
}
