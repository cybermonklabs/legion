import type { ShellMountContribution } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { useGoTo } from "../shell/go-to";

function GoToSettings(): null {
  const goTo = useGoTo();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-settings",
      keys: "g s",
      label: "Go to Settings",
      order: 70,
      run: () => goTo("/settings"),
    },
  ]);
  return null;
}

export const contribution = {
  id: "go-settings",
  Mount: GoToSettings,
  order: 60,
  place: "signed-in",
} satisfies ShellMountContribution;
