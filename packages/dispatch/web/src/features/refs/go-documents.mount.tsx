import { useLocation } from "react-router-dom";

import type { ShellMountContribution } from "../../contributions/mount";
import { useKeymap } from "../../hooks/keymap";
import { useProjectHere } from "../conversation-tree/tree-here";
import { useGoTo } from "../shell/go-to";
import { buildProjectPath } from "./page-routes";

function GoToDocuments(): null {
  const goTo = useGoTo();
  const { pathname, search } = useLocation();
  const project = useProjectHere(pathname, search);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-documents",
      keys: "g d",
      label: "Go to Documents",
      order: 80,
      run: () => {
        if (project !== undefined) goTo(buildProjectPath({ kind: "documents", project }));
      },
      when: () => project !== undefined,
    },
  ]);
  return null;
}

export const contribution = {
  id: "go-documents",
  Mount: GoToDocuments,
  order: 50,
  place: "signed-in",
} satisfies ShellMountContribution;
