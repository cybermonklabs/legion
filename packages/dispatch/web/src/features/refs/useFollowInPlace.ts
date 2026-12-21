import { type MouseEvent, useCallback, useContext } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import { isPlainClick, opensInThisTab } from "./picture-lightbox";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "./WorkspaceLink";

const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

/** Routes a plain click on an internal Markdown link without reloading the dashboard. */
export function useFollowInPlace(): (event: MouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const workspace = useContext(AgentWorkspaceNavigation);
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: MouseEvent<HTMLElement>) => {
      if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(anchor instanceof HTMLAnchorElement) || !event.currentTarget.contains(anchor)) return;
      if (!opensInThisTab(anchor)) return;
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
