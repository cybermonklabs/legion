import { type ReactNode, useCallback } from "react";

import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { useKeymap } from "../shell/keymap";
import { NewIssue } from "./NewIssue";

function CreateIssue(): ReactNode {
  const [open, setOpen] = useShellMount("create-issue");
  const close = useCallback(() => setOpen(false), [setOpen]);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "create",
      keys: "c",
      label: "Create issue",
      order: 40,
      run: () => setOpen(true),
    },
  ]);
  return open ? <NewIssue onClose={close} /> : null;
}

export const contribution = {
  id: "create-issue",
  order: 30,
  place: "overlay",
  Mount: CreateIssue,
} satisfies ShellMountContribution;
