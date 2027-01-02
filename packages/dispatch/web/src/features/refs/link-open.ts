import type { OpenLink } from "@legion/proof-editor";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useContext, useLayoutEffect, useRef } from "react";
import { type Location, useLocation, useNavigate } from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import { isPlainClick } from "../../lib/plain-click";
import { artifactVersionUrl } from "../artifacts/version-address";
import { downloadsFile, fileAtVersion, writtenTarget } from "./file-address";
import { fetchArtifactID, fetchReferenceHref, needsSpecSlug } from "./reference-target";
import { parseNodeReference, referenceHref } from "./routes";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "./WorkspaceLink";

const SERVER_PATH = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;
const MARKDOWN_BODY = ".dispatch-markdown, [data-markdown-body], [data-markdown-preview]";
const DISPATCH_REFERENCE = /^dispatch:\/\//i;

// The location is shared with the shell and editor even when a route wraps its navigator.
const lastSameTabLink = new WeakMap<Location, symbol>();

function safeURL(target: string): URL | undefined {
  if (target.trim() === "") return;
  try {
    const url = new URL(target, window.location.href);
    if (["http:", "https:", "mailto:", "tel:"].includes(url.protocol)) return url;
  } catch {
    // An invalid URL has no destination.
  }
  return undefined;
}

function stillBlank(tab: Window): boolean {
  try {
    return !tab.closed && tab.location.href === "about:blank";
  } catch {
    return false;
  }
}

export function canOpenLink(target: string): boolean {
  if (!DISPATCH_REFERENCE.test(target)) return safeURL(target) !== undefined;
  const route = parseNodeReference(target);
  return route !== undefined && referenceHref(route) !== undefined;
}

export function useLinkOpener(): OpenLink {
  const navigate = useNavigate();
  const location = useLocation();
  const live = useRef<{ location: Location } | null>(null);
  useLayoutEffect(() => {
    live.current = { location };
    return () => {
      live.current = null;
    };
  }, [location]);
  const client = useQueryClient();
  const workspace = useContext(AgentWorkspaceNavigation);
  const latest = useRef({ client, navigate, workspace });
  latest.current = { client, navigate, workspace };
  return useCallback((target, { newTab, source }) => {
    const { client, navigate, workspace } = latest.current;
    function open(path: string): void {
      const url = safeURL(path);
      if (url === undefined) return;
      const server = url.origin === window.location.origin && SERVER_PATH.test(url.pathname);
      const inApp = dispatchOrigins().includes(url.origin) && !SERVER_PATH.test(url.pathname);
      if (newTab || (!inApp && !server)) {
        window.open(url.href, "_blank", "noopener,noreferrer");
        return;
      }
      const entry = live.current?.location;
      if (entry !== undefined) lastSameTabLink.set(entry, Symbol());
      if (server) {
        window.location.assign(url.href);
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

    function openWhenRead(read: Promise<string | undefined>): void {
      if (newTab) {
        // The read can outlast user activation. Isolate the synchronous blank tab before loading it.
        const tab = window.open("about:blank", "_blank");
        if (tab === null) return;
        tab.opener = null;
        void read.then((href) => {
          if (!stillBlank(tab)) return;
          const url = href === undefined ? undefined : safeURL(href);
          if (url?.origin === window.location.origin) tab.location.replace(url.href);
          else tab.close();
        });
        return;
      }
      const origin = live.current;
      if (origin === null) return;
      const pageAddress = window.location.href;
      const intent = Symbol();
      lastSameTabLink.set(origin.location, intent);
      void read.then((href) => {
        if (
          href !== undefined &&
          live.current === origin &&
          window.location.href === pageAddress &&
          lastSameTabLink.get(origin.location) === intent
        ) {
          open(href);
        }
      });
    }

    if (!DISPATCH_REFERENCE.test(target)) {
      const file = fileAtVersion(target);
      if (file?.downloads === undefined) {
        open(file?.link ?? target);
        return;
      }
      const { route, version } = file.downloads;
      openWhenRead(
        fetchArtifactID(client, route)
          .catch(() => undefined)
          .then((id) => {
            if (id === undefined) return file.link;
            window.location.assign(artifactVersionUrl(id, version, { download: true }));
            return undefined;
          })
      );
      return;
    }
    const route = parseNodeReference(target);
    if (route === undefined) return;
    if (needsSpecSlug(route)) {
      openWhenRead(fetchReferenceHref(client, route, { strictPin: true }));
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
      const href = anchor.getAttribute("href") ?? "";
      const target = writtenTarget(anchor);
      const route = DISPATCH_REFERENCE.test(target) ? parseNodeReference(target) : undefined;
      const readsFirst = route === undefined ? downloadsFile(anchor) : needsSpecSlug(route);
      const plain = isPlainClick(event);
      const modified =
        !event.altKey &&
        !event.shiftKey &&
        (event.button === 1 || (event.button === 0 && (event.ctrlKey || event.metaKey)));
      if (readsFirst && (plain || modified)) {
        event.preventDefault();
        openLink(target, { newTab: modified, source: anchor });
        return;
      }
      const url = safeURL(href);
      if (url === undefined) {
        event.preventDefault();
        if (plain && route !== undefined) openLink(target, { newTab: false, source: anchor });
        return;
      }
      if (!plain || (url.origin === window.location.origin && SERVER_PATH.test(url.pathname)))
        return;
      event.preventDefault();
      openLink(url.href, { newTab: false, source: anchor });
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
