import {
  createContext,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useContext,
  useEffect,
} from "react";
import { Link, type LinkProps } from "react-router-dom";

import { parseAgentLivePath } from "./page-routes";
import { isPlainClick, opensInThisTab } from "./picture-lightbox";

export interface AgentWorkspaceLinkState {
  activeSession: string | null;
  open: (sessionId: string, source: HTMLAnchorElement) => boolean;
  shown: boolean;
}

export const AgentWorkspaceNavigation = createContext<AgentWorkspaceLinkState | null>(null);

/** Only a standalone live view can replace a pane. Leave an explicit query or fragment intact. */
export function openStandaloneAgentPath(
  workspace: AgentWorkspaceLinkState | null,
  source: HTMLAnchorElement,
  pathname: string,
  search = "",
  hash = ""
): boolean {
  if (workspace === null || search !== "" || hash !== "") return false;
  const sessionId = parseAgentLivePath(pathname)?.left;
  return sessionId != null && workspace.open(sessionId, source);
}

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
    !opensInThisTab(anchor) ||
    anchor.origin !== window.location.origin
  )
    return;
  if (openStandaloneAgentPath(workspace, anchor, anchor.pathname, anchor.search, anchor.hash)) {
    event.preventDefault();
  }
}

/** Markdown can render native anchors outside React Router's Link component. */
export function useWorkspaceDocumentLinks(workspace: AgentWorkspaceLinkState): void {
  useEffect(() => {
    const follow = (event: MouseEvent) => {
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      // The editor owns clicks in editable text. A drag that ends on a link also stays native.
      if (
        !(anchor instanceof HTMLAnchorElement) ||
        anchor.isContentEditable ||
        window.getSelection()?.isCollapsed === false
      )
        return;
      followWorkspaceLink(workspace, event, anchor);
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
