import type { OpenLink } from "@legion/proof-editor";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useContext, useLayoutEffect, useRef } from "react";
import { useNavigate } from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import { isPlainClick } from "./picture-lightbox";
import { fetchReferenceHref, needsSpecSlug } from "./reference-target";
import { parseNodeReference, referenceHref } from "./routes";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "./WorkspaceLink";

const SERVER_PATH = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;
const MARKDOWN_BODY = ".dispatch-markdown, [data-markdown-body], [data-markdown-preview]";
const DISPATCH_REFERENCE = /^dispatch:\/\//i;

function safeURL(target: string): URL | undefined {
  if (target.trim() === "") return;
  try {
    const url = new URL(target, window.location.href);
    if (["http:", "https:", "mailto:", "tel:"].includes(url.protocol)) return url;
  } catch {
    // An invalid URL has no destination.
  }
}

export function useLinkOpener(): OpenLink {
  const navigate = useNavigate();
  const client = useQueryClient();
  const workspace = useContext(AgentWorkspaceNavigation);
  const latest = useRef({ client, navigate, workspace });
  latest.current = { client, navigate, workspace };
  return useCallback((target, { newTab, source }) => {
    const { client, navigate, workspace } = latest.current;
    function open(path: string): void {
      const url = safeURL(path);
      if (url === undefined) return;
      const inApp = dispatchOrigins().includes(url.origin) && !SERVER_PATH.test(url.pathname);
      if (newTab || !inApp) {
        if (!newTab && url.origin === window.location.origin && SERVER_PATH.test(url.pathname)) {
          window.location.assign(url.href);
        } else {
          window.open(url.href, "_blank", "noopener,noreferrer");
        }
        return;
      }
      if (
        source &&
        openStandaloneAgentPath(workspace, source, url.pathname, url.search, url.hash)
      ) {
        return;
      }
      navigate({
        pathname: url.pathname.replace(/^\/{2,}/u, "/"),
        search: url.search,
        hash: url.hash,
      });
    }

    if (!DISPATCH_REFERENCE.test(target)) {
      open(target);
      return;
    }
    const route = parseNodeReference(target);
    if (route === undefined) return;
    if (needsSpecSlug(route)) {
      if (newTab) {
        // The slug read can outlast user activation. Isolate the synchronous blank tab before loading it.
        const tab = window.open("about:blank", "_blank");
        if (tab === null) return;
        tab.opener = null;
        void fetchReferenceHref(client, route).then((href) => {
          const url = href === undefined ? undefined : safeURL(href);
          if (url?.origin === window.location.origin) tab.location.replace(url.href);
          else tab.close();
        });
        return;
      }
      void fetchReferenceHref(client, route).then((href) => {
        if (href !== undefined) open(href);
      });
      return;
    }
    const href = referenceHref(route);
    if (href !== undefined) open(href);
  }, []);
}

export function LinkClickHost(): ReactNode {
  const openLink = useLinkOpener();
  useLayoutEffect(() => {
    const click = (event: MouseEvent) => {
      if (event.defaultPrevented) return;
      const path = event.composedPath();
      const anchor = path.find(
        (element): element is HTMLAnchorElement => element instanceof HTMLAnchorElement
      );
      if (
        anchor === undefined ||
        anchor.hasAttribute("download") ||
        !path.some((element) => element instanceof Element && element.matches(MARKDOWN_BODY))
      )
        return;
      const href = anchor.getAttribute("href");
      const target = anchor.dataset.dispatchRef ?? anchor.dataset.dispatchHref ?? href;
      if (target === null) return;
      const url = safeURL(target);
      if (
        (url === undefined && !DISPATCH_REFERENCE.test(target)) ||
        (!isPlainClick(event) && safeURL(href ?? "") === undefined)
      ) {
        event.preventDefault();
        return;
      }
      if (!isPlainClick(event)) return;
      if (url?.origin === window.location.origin && SERVER_PATH.test(url.pathname)) return;
      event.preventDefault();
      openLink(target, { newTab: false, source: anchor });
    };
    document.addEventListener("click", click);
    document.addEventListener("auxclick", click);
    return () => {
      document.removeEventListener("click", click);
      document.removeEventListener("auxclick", click);
    };
  }, [openLink]);
  return null;
}
