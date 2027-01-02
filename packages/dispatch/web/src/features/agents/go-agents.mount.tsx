import type { ShellMountContribution } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { useGoTo } from "../shell/go-to";

function GoToAgents(): null {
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
  Mount: GoToAgents,
  order: 40,
  place: "signed-in",
} satisfies ShellMountContribution;
