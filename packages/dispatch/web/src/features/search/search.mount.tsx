import { type ReactNode, useCallback } from "react";

import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { useKeymap } from "../shell/keymap";
import { ShellSearch } from "./ShellSearch";

function Search(): ReactNode {
  const [open, setOpen] = useShellMount("search");
  const close = useCallback(() => setOpen(false), [setOpen]);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search and actions",
      order: 10,
      run: () => setOpen(true),
    },
    {
      effect: "moves the reader",
      id: "search-only",
      keys: "/",
      label: "Search",
      order: 20,
      palette: false,
      run: () => setOpen(true),
    },
    {
      effect: "moves the reader",
      id: "go-project",
      keys: "g p",
      label: "Go to project…",
      order: 90,
      palette: false,
      run: () => setOpen(true),
    },
  ]);
  return <ShellSearch onClose={close} open={open} />;
}

export const contribution = {
  id: "search",
  order: 10,
  place: "overlay",
  Mount: Search,
} satisfies ShellMountContribution;
