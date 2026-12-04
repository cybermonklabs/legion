import {
  createContext,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useContext,
  useEffect,
} from "react";
import { Link, type LinkProps } from "react-router-dom";

import { parseAgentLivePath } from "./page-routes";
import { isPlainClick } from "./picture-lightbox";

export interface AgentWorkspaceLinkState {
  activeSession: string | null;
  open: (sessionId: string) => boolean;
  shown: boolean;
}

export const AgentWorkspaceNavigation = createContext<AgentWorkspaceLinkState | null>(null);

/** Preserve the standalone URL for sharing and new tabs. A plain click can open in the active
 *  pane instead. The workspace decides whether this click needs a new history entry. */
function followWorkspaceLink(
  workspace: AgentWorkspaceLinkState | null,
  event: MouseEvent | ReactMouseEvent<HTMLElement>,
  anchor: HTMLAnchorElement
): void {
  if (
    workspace === null ||
    event.defaultPrevented ||
    !isPlainClick("nativeEvent" in event ? event.nativeEvent : event) ||
    (anchor.target !== "" && anchor.target !== "_self") ||
    anchor.hasAttribute("download") ||
    anchor.origin !== window.location.origin ||
    anchor.search !== "" ||
    anchor.hash !== ""
  )
    return;
  const sessionId = parseAgentLivePath(anchor.pathname)?.left;
  if (sessionId != null && workspace.open(sessionId)) event.preventDefault();
}

/** Markdown can render native anchors outside React Router's Link component. */
export function useWorkspaceDocumentLinks(workspace: AgentWorkspaceLinkState): void {
  useEffect(() => {
    const follow = (event: MouseEvent) => {
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (anchor instanceof HTMLAnchorElement) followWorkspaceLink(workspace, event, anchor);
    };
    document.addEventListener("click", follow);
    return () => document.removeEventListener("click", follow);
  }, [workspace]);
}

export function WorkspaceLink({ onClick, ...props }: LinkProps): ReactNode {
  const workspace = useContext(AgentWorkspaceNavigation);
  return (
    <Link
      {...props}
      onClick={(event) => {
        onClick?.(event);
        if (!props.reloadDocument) followWorkspaceLink(workspace, event, event.currentTarget);
      }}
    />
  );
}
