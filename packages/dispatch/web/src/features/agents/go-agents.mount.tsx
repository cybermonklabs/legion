import type { ReactNode } from "react";

import type { ShellMountContribution } from "../../contributions/mount";
import { useGoTo } from "../shell/go-to";
import { useKeymap } from "../shell/keymap";

function GoToAgents(): ReactNode {
  const goTo = useGoTo();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-agents",
      keys: "g a",
      label: "Go to Agents",
      order: 60,
      run: () => goTo("/agents"),
    },
  ]);
  return null;
}

export const contribution = {
  id: "go-agents",
  order: 40,
  place: "signed-in",
  Mount: GoToAgents,
} satisfies ShellMountContribution;
