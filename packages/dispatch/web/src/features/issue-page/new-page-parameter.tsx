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

/** The query parameter that opens the new issue page on one issue's addresses. */
const PARAMETER = "issue_page";

/** The one value of `PARAMETER` that opens the new page; any other is as no parameter. */
const NEW_PAGE = "new";

/** A modal dialog the page draws over itself, which a move in place would leave standing over the
 *  page it moved to, with its scroll lock and its keys. Details' own sheet, a modal dialog at phone
 *  width, is none: it closes as a link in it is pressed (`Margin.tsx`'s `closeOnLink`). A dialog
 *  drawn inside Details is one. */
const MODAL_DIALOG = `[aria-modal="true"]:not([${DETAILS_ATTRIBUTE}]), [role="dialog"]:not([${DETAILS_ATTRIBUTE}])`;

/**
 * The key of the issue whose address `pathname` + `search` is, where that address carries
 * `?issue_page=new`, and undefined for every other address: an issue's address without it or with
 * another value of it, and the address of any page that is no issue's.
 */
export function newPageIssue(pathname: string, search: string): string | undefined {
  if (new URLSearchParams(search).get(PARAMETER) !== NEW_PAGE) return undefined;
  return parseIssuePath(pathname, search)?.key;
}

/** Whether an address, its `pathname` and `search`, is one of the issue `key` that names no
 *  `issue_page` of its own: the addresses `?issue_page=new` is added to. */
function keeps(key: string, pathname: string, search: string): boolean {
  return parseIssuePath(pathname)?.key === key && !new URLSearchParams(search).has(PARAMETER);
}

/**
 * `to`, read as a path, with `?issue_page=new` added where it is an address of the issue `key`
 * that names no `issue_page` of its own, after the parameters it has, its hash kept; every other
 * target as it is.
 */
function keepNewPage(key: string, to: To): Partial<Path> {
  const path = typeof to === "string" ? parsePath(to) : to;
  const search = path.search ?? "";
  if (!keeps(key, path.pathname ?? "", search)) return path;
  const query = new URLSearchParams(search);
  query.set(PARAMETER, NEW_PAGE);
  return { ...path, search: `?${query}` };
}

/**
 * Keeps `?issue_page=new` on the addresses of the issue it opened the new page on. While the
 * address carries it, the router's navigator is handed on with `keepNewPage` applied to every
 * address it is given: the `href` of each link drawn under this (which a copy and a new tab
 * take) and each move a link, a key or the page makes (whose history entry a reload and Back
 * open). So the address carries the parameter before the page draws it, and every page that
 * reads the choice reads it there. A move to another issue or to a page that is no issue's adds
 * nothing, and from there the reader's setting holds again. A push to the address the reader is
 * at, once the parameter is added, replaces that entry, by the router's own rule for a link
 * (`createPath`, which counts an empty `?` or `#` as nothing): the router compares a link's
 * target, which lacks the parameter, with the address, which carries it, and so pushes where it
 * would replace. A link the router does not draw, a rendered body's `<a href>`, is heard on the
 * document, after every handler of the page: a plain click on one to an address of the issue
 * that names no `issue_page`, which no handler has taken (a `Link`, a row's words that follow
 * their own in place), is followed through the same push, so the document is not loaded again at
 * the address without the parameter. Such a link at any origin of this Dispatch
 * (`dispatchOrigins`: the page's own, each other address the server serves, each it served
 * before) is followed on the page's own origin, with its path, query and fragment. Inside a modal
 * dialog the page draws over itself, the click loads the kept address instead, the parameter on
 * it, so the dialog goes with the document rather than stand over the page a move in place would
 * draw under it. A click with a key held or with another button, and a link to a download, to
 * another window, to an origin Dispatch does not name or inside an SVG, are the browser's; a link
 * inside an editable text, by the nearest element that names `contenteditable`, is the editor's.
 * A load of an address is not seen here. With no parameter in the address the router's own
 * navigator is handed on unchanged, and no click is heard. No
 * `<Router>` may stand inside another, so this provides the router's own navigation context
 * again, its navigator alone replaced.
 */
export function KeepNewIssuePage({ children }: { children: ReactNode }): ReactNode {
  const outer = useContext(UNSAFE_NavigationContext);
  const location = useLocation();
  const key = newPageIssue(location.pathname, location.search);
  // The address the reader is at, read as a push is made: the context below changes only with
  // the issue and the router's own, never at each move within the issue.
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
    // In the bubble phase on the document, so every handler of the page has run first: React
    // hears a click on its root, below the document, and a handler that took it prevented it.
    const follow = (event: MouseEvent) => {
      if (event.defaultPrevented || !isPlainClick(event)) return;
      // The link is read from the press's own path, which the browser fixed as it dispatched the
      // press, and not from its target: a handler that ran before the document can take the
      // pressed element out of its link, as Details at phone width does when a link in it is
      // pressed (`Margin.tsx` closes it, and its words leave the link).
      const anchor = event
        .composedPath()
        .find((node) => node instanceof Element && node.matches("a[href]"));
      // A link inside an editable text is the editor's: a plain click puts the caret in it, as
      // the document editor does. `isContentEditable` is the nearest element that names
      // `contenteditable` deciding, so a part drawn as `contenteditable="false"` (a block's header
      // and footer in the row editor) is no editable text, and its links are followed.
      if (!(anchor instanceof HTMLAnchorElement) || anchor.isContentEditable) return;
      if (anchor.hasAttribute("download") || anchor.hasAttribute("target")) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin)) return;
      // A link that names the parameter itself, a hash link among them (its `href` is resolved
      // against the address, which carries it), is the browser's.
      if (!keeps(key, url.pathname, url.search)) return;
      event.preventDefault();
      const to = { hash: url.hash, pathname: url.pathname, search: url.search };
      if (anchor.closest(MODAL_DIALOG) === null) {
        handedOn.push(to);
        return;
      }
      const kept = handedOn.createHref(to);
      // A move that changes only the hash is no load of a document, and the dialog would stay.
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
