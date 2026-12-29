import { type ReactNode, useContext, useEffect, useMemo, useRef } from "react";
import {
  createPath,
  type Navigator,
  type Path,
  parsePath,
  type To,
  UNSAFE_NavigationContext,
  useLocation,
} from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import { parseIssuePath } from "../refs/page-routes";
import { isPlainClick } from "../refs/picture-lightbox";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

const PARAMETER = "issue_page";

const NEW_PAGE = "new";

const MODAL_DIALOG = `[aria-modal="true"]:not([${DETAILS_ATTRIBUTE}]), [role="dialog"]:not([${DETAILS_ATTRIBUTE}])`;

export function newPageIssue(pathname: string, search: string): string | undefined {
  if (new URLSearchParams(search).get(PARAMETER) !== NEW_PAGE) return undefined;
  return parseIssuePath(pathname, search)?.key;
}

function keeps(key: string, pathname: string, search: string): boolean {
  return parseIssuePath(pathname)?.key === key && !new URLSearchParams(search).has(PARAMETER);
}

function keepNewPage(key: string, to: To): Partial<Path> {
  const path = typeof to === "string" ? parsePath(to) : to;
  const search = path.search ?? "";
  if (!keeps(key, path.pathname ?? "", search)) return path;
  const query = new URLSearchParams(search);
  query.set(PARAMETER, NEW_PAGE);
  return { ...path, search: `?${query}` };
}

export function KeepNewIssuePage({ children }: { children: ReactNode }): ReactNode {
  const outer = useContext(UNSAFE_NavigationContext);
  const location = useLocation();
  const key = newPageIssue(location.pathname, location.search);
  const here = useRef<Path>(location);
  here.current = location;
  const context = useMemo(() => {
    if (key === undefined) return outer;
    const { navigator } = outer;
    const keeping: Navigator = {
      createHref: (to) => navigator.createHref(keepNewPage(key, to)),
      encodeLocation: navigator.encodeLocation,
      go: (delta) => navigator.go(delta),
      push: (to, state, options) => {
        const kept = keepNewPage(key, to);
        if (createPath(kept) === createPath(here.current)) navigator.replace(kept, state, options);
        else navigator.push(kept, state, options);
      },
      replace: (to, state, options) => navigator.replace(keepNewPage(key, to), state, options),
    };
    return { ...outer, navigator: keeping };
  }, [key, outer]);
  const { navigator: handedOn } = context;
  useEffect(() => {
    if (key === undefined) return;
    const follow = (event: MouseEvent) => {
      if (event.defaultPrevented || !isPlainClick(event)) return;
      const anchor = event
        .composedPath()
        .find((node) => node instanceof Element && node.matches("a[href]"));
      if (!(anchor instanceof HTMLAnchorElement) || anchor.isContentEditable) return;
      if (anchor.hasAttribute("download") || anchor.hasAttribute("target")) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin)) return;
      if (!keeps(key, url.pathname, url.search)) return;
      event.preventDefault();
      const to = { hash: url.hash, pathname: url.pathname, search: url.search };
      if (anchor.closest(MODAL_DIALOG) === null) {
        handedOn.push(to);
        return;
      }
      const kept = handedOn.createHref(to);
      const target = new URL(kept, window.location.href);
      const hashOnly =
        target.hash !== "" &&
        target.pathname === window.location.pathname &&
        target.search === window.location.search;
      window.location.assign(kept);
      if (hashOnly) window.location.reload();
    };
    document.addEventListener("click", follow);
    return () => document.removeEventListener("click", follow);
  }, [key, handedOn]);
  return (
    <UNSAFE_NavigationContext.Provider value={context}>
      {children}
    </UNSAFE_NavigationContext.Provider>
  );
}
