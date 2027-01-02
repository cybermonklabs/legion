import type { ShellMountContribution } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { useGoTo } from "../shell/go-to";

function GoToInbox(): null {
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
  Mount: GoToInbox,
  order: 30,
  place: "signed-in",
} satisfies ShellMountContribution;
