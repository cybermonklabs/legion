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
import { downloadsFile } from "../refs/file-address";
import { parseIssuePath } from "../refs/page-routes";
import { isPlainClick } from "../refs/picture-lightbox";
import { DETAILS_ATTRIBUTE } from "./details-attribute";

const PARAMETER = "issue_page";

const NEW_PAGE = "new";

const MODAL_DIALOG = `[aria-modal="true"]:not([${DETAILS_ATTRIBUTE}]), [role="dialog"]:not([${DETAILS_ATTRIBUTE}])`;

interface IssueParameter {
  readonly name: string;
  readonly value: string;
}

function parameterIssue(
  { name, value }: IssueParameter,
  pathname: string,
  search: string
): string | undefined {
  if (new URLSearchParams(search).get(name) !== value) return undefined;
  return parseIssuePath(pathname, search)?.key;
}

export function newPageIssue(pathname: string, search: string): string | undefined {
  return parameterIssue({ name: PARAMETER, value: NEW_PAGE }, pathname, search);
}

function keeps(name: string, key: string, pathname: string, search: string): boolean {
  return parseIssuePath(pathname)?.key === key && !new URLSearchParams(search).has(name);
}

function keepParameter({ name, value }: IssueParameter, key: string, to: To): Partial<Path> {
  const path = typeof to === "string" ? parsePath(to) : to;
  const search = path.search ?? "";
  if (!keeps(name, key, path.pathname ?? "", search)) return path;
  const query = new URLSearchParams(search);
  query.set(name, value);
  return { ...path, search: `?${query}` };
}

export function KeepNewIssuePage({ children }: { children: ReactNode }): ReactNode {
  return (
    <KeepIssueParameter name={PARAMETER} value={NEW_PAGE}>
      {children}
    </KeepIssueParameter>
  );
}

export function KeepIssueParameter({
  children,
  name,
  value,
}: IssueParameter & { children: ReactNode }): ReactNode {
  const outer = useContext(UNSAFE_NavigationContext);
  const location = useLocation();
  const key = parameterIssue({ name, value }, location.pathname, location.search);
  const here = useRef<Path>(location);
  here.current = location;
  const context = useMemo(() => {
    if (key === undefined) return outer;
    const { navigator } = outer;
    const keeping: Navigator = {
      createHref: (to) => navigator.createHref(keepParameter({ name, value }, key, to)),
      encodeLocation: navigator.encodeLocation,
      go: (delta) => navigator.go(delta),
      push: (to, state, options) => {
        const kept = keepParameter({ name, value }, key, to);
        if (createPath(kept) === createPath(here.current)) navigator.replace(kept, state, options);
        else navigator.push(kept, state, options);
      },
      replace: (to, state, options) =>
        navigator.replace(keepParameter({ name, value }, key, to), state, options),
    };
    return { ...outer, navigator: keeping };
  }, [key, name, outer, value]);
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
      if (downloadsFile(anchor)) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin)) return;
      if (!keeps(name, key, url.pathname, url.search)) return;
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
  }, [key, handedOn, name]);
  return (
    <UNSAFE_NavigationContext.Provider value={context}>
      {children}
    </UNSAFE_NavigationContext.Provider>
  );
}
