import type { ReactNode } from "react";

import type { ShellMountContribution } from "../../contributions/mount";
import { useGoTo } from "../shell/go-to";
import { useKeymap } from "../shell/keymap";

function GoToSettings(): ReactNode {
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
  order: 50,
  place: "signed-in",
  Mount: GoToSettings,
} satisfies ShellMountContribution;
