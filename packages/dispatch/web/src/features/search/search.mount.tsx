import type { ReactNode } from "react";

import { useLoadAfterDraw } from "../../components/late-parts";
import { type ShellMountContribution, useShellMount } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { ShellSearch } from "./ShellSearch";
import { loadSearchPalette } from "./search-palette-store";

function Search(): ReactNode {
  const [open, setOpen] = useShellMount("search");
  useLoadAfterDraw(loadSearchPalette);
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
  return <ShellSearch onClose={() => setOpen(false)} open={open} />;
}

export const contribution = {
  id: "search",
  Mount: Search,
  order: 10,
  place: "overlay",
} satisfies ShellMountContribution;
