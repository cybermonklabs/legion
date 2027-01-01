import type { ReactNode } from "react";

import type { ShellMountContribution } from "../../contributions/mount";
import { useGoTo } from "../shell/go-to";
import { useKeymap } from "../shell/keymap";

function GoToInbox(): ReactNode {
  const goTo = useGoTo();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-inbox",
      keys: "g i",
      label: "Go to Inbox",
      order: 50,
      run: () => goTo("/"),
    },
  ]);
  return null;
}

export const contribution = {
  id: "go-inbox",
  order: 30,
  place: "signed-in",
  Mount: GoToInbox,
} satisfies ShellMountContribution;
