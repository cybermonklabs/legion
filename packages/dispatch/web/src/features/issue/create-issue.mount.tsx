import type { ReactNode } from "react";

import { useLoadAfterDraw } from "../../components/late-parts";
import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { loadCreateIssue } from "./create-issue-store";
import { NewIssue } from "./NewIssue";

function CreateIssue(): ReactNode {
  const [open, setOpen] = useShellMount("create-issue");
  useLoadAfterDraw(loadCreateIssue);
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
  return open ? <NewIssue onClose={() => setOpen(false)} /> : null;
}

export const contribution = {
  id: "create-issue",
  Mount: CreateIssue,
  order: 30,
  place: "overlay",
} satisfies ShellMountContribution;
