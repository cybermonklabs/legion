import {
  createContext,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  type Ref,
  useContext,
  useEffect,
} from "react";
import { Link, type LinkProps } from "react-router-dom";
import { isPlainClick, opensInThisTab } from "../../lib/plain-click";
import { parseAgentLivePath } from "./page-routes";

export interface AgentWorkspaceLinkState {
  activeSession: string | null;
  open: (sessionId: string, source: HTMLElement) => boolean;
  shown: boolean;
}

export const AgentWorkspaceNavigation = createContext<AgentWorkspaceLinkState | null>(null);

export function openStandaloneAgentPath(
  workspace: AgentWorkspaceLinkState | null,
  source: HTMLElement,
  pathname: string,
  search = "",
  hash = ""
): boolean {
  if (workspace === null || search !== "" || hash !== "") return false;
  const sessionId = parseAgentLivePath(pathname)?.left;
  return sessionId != null && workspace.open(sessionId, source);
}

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

export function useWorkspaceDocumentLinks(workspace: AgentWorkspaceLinkState): void {
  useEffect(() => {
    const follow = (event: MouseEvent) => {
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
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

export function useFollowWorkspaceLink(): (event: ReactMouseEvent<HTMLAnchorElement>) => void {
  const workspace = useContext(AgentWorkspaceNavigation);
  return (event) => followWorkspaceLink(workspace, event, event.currentTarget);
}

export function WorkspaceLink({
  onClick,
  ...props
}: LinkProps & { readonly ref?: Ref<HTMLAnchorElement> }): ReactNode {
  const follow = useFollowWorkspaceLink();
  return (
    <Link
      {...props}
      onClick={(event) => {
        onClick?.(event);
        if (!props.reloadDocument) follow(event);
      }}
    />
  );
}
