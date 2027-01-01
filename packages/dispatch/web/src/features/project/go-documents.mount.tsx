import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import type { ShellMountContribution } from "../../contributions/mount";
import { useProjectHere } from "../conversation-tree/tree-here";
import { buildProjectPath } from "../refs/page-routes";
import { useGoTo } from "../shell/go-to";
import { useKeymap } from "../shell/keymap";

function GoToDocuments(): ReactNode {
  const goTo = useGoTo();
  const { pathname, search } = useLocation();
  const project = useProjectHere(pathname, search);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-documents",
      keys: "g d",
      label: "Go to Documents",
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
  order: 60,
  place: "signed-in",
  Mount: GoToDocuments,
} satisfies ShellMountContribution;
