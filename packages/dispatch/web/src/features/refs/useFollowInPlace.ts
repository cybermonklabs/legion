import { type MouseEvent as ReactMouseEvent, useCallback, useContext } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { dispatchOrigins } from "../../api/origins";
import { isPlainClick, opensInThisTab } from "../../lib/plain-click";
import { downloadsFile } from "./file-address";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "./WorkspaceLink";

const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

export function useFollowInPlace(): (event: MouseEvent | ReactMouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const workspace = useContext(AgentWorkspaceNavigation);
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: MouseEvent | ReactMouseEvent<HTMLElement>) => {
      const click = "nativeEvent" in event ? event.nativeEvent : event;
      if (event.defaultPrevented || !isPlainClick(click)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      const region = event.currentTarget;
      if (!(anchor instanceof HTMLAnchorElement) || !(region instanceof Node)) return;
      if (!region.contains(anchor)) return;
      if (!opensInThisTab(anchor) || downloadsFile(anchor)) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin) || SERVER_ROOT.test(url.pathname)) return;
      event.preventDefault();
      if (openStandaloneAgentPath(workspace, anchor, url.pathname, url.search, url.hash)) return;
      const path = `${url.pathname}${url.search}${url.hash}`;
      navigate(path, { replace: path === current });
    },
    [current, navigate, workspace]
  );
}
