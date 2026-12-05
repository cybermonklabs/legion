import {
  type MouseEvent as ReactMouseEvent,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useRef,
} from "react";
import { type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import {
  type AgentWorkspaceLinkState,
  AgentWorkspaceNavigation,
  openStandaloneAgentPath,
} from "../refs/WorkspaceLink";

/** The path roots the server answers itself and the page has no route for: its API, sign-in,
 *  sockets, health and built assets (`serverRoots` and `assetRoots` of
 *  `packages/envoy/internal/dispatch/routes/router.go`). */
const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

/** A modal dialog drawn inside a box (such as the phone thread dialog or a Reviews dialog): a
 *  move in place would leave the dialog, its scroll lock and its keys standing over the page it
 *  moved to, so links inside it are left to the browser (or to `KeepNewIssuePage`'s full load
 *  under `?issue_page=new`). */
const INNER_MODAL_DIALOG = '[aria-modal="true"], [role="dialog"]';

/**
 * The `<a href>` inside `container` that `event` pressed, read from `event.composedPath()` so it
 * is still found when a capture-phase listener (such as phone Details' `closeOnLink`) takes the
 * pressed element or its link out of the page before the bubble phase reaches this listener.
 * Returns `null` when the press did not pass through `container`, when no HTML anchor stood inside
 * `container` on the press's path (including SVG links), or when a modal dialog stood between the
 * link and `container` (`container` itself is excluded by stopping before `boxAt`, so phone
 * Details' own `<aside role="dialog" aria-modal="true">` still follows its links).
 */
function anchorInBox(event: MouseEvent, container: Element): HTMLAnchorElement | null {
  const path = event.composedPath();
  const boxAt = path.indexOf(container);
  if (boxAt === -1) return null;
  let anchor: HTMLAnchorElement | null = null;
  for (let index = 0; index < boxAt; index += 1) {
    const node = path[index];
    if (!(node instanceof Element)) continue;
    if (node.matches(INNER_MODAL_DIALOG)) return null;
    if (anchor === null && node.matches("a[href]")) {
      if (!(node instanceof HTMLAnchorElement)) return null;
      anchor = node;
    }
  }
  return anchor;
}

/**
 * Follows an address of this application pressed inside `container` in place, on a plain click,
 * as a link the router draws does: rendered HTML (`MarkdownBody`, `PostBody`, `PostPreview`,
 * `SentenceParts`, `EventBody`, `linkRowReferences`) draws plain `<a>` elements whose links would
 * otherwise load the whole page again. An address at any origin of this Dispatch
 * (`dispatchOrigins`) is followed on the page's own, where the reader holds a session. A click
 * with a key held or with another button, a link inside an editable text, a link to a download,
 * to another window, to an origin Dispatch does not name or to a path the server answers itself
 * (`SERVER_ROOT`), a link whose href the URL parser refuses, whose URL is neither `http:` nor
 * `https:` (a `blob:` URL names a Dispatch origin but no path of the page) or whose path starts
 * with `//` (which the history API reads as another host's address, so `appHref` refuses it too),
 * a link inside an inner modal dialog, and a click already prevented by a router `Link`, a
 * picture (`DispatchPicture`), or any earlier handler are left untouched. A link to the address
 * the reader is at replaces it, as the router's `Link` does, so Back leaves the page as it does
 * from a tie's chip to that address. Where the page stands in an agent workspace (`workspace`,
 * `AgentWorkspaceNavigation`), a standalone agent's live view opens in its pane instead
 * (`openStandaloneAgentPath`), as `main`'s own rule for a row's words does.
 *
 * Returns `true` when it followed the press and called `event.preventDefault()`.
 */
export function followInPlace(
  event: MouseEvent,
  container: Element,
  navigate: NavigateFunction,
  current: string,
  workspace: AgentWorkspaceLinkState | null
): boolean {
  if (event.defaultPrevented || !isPlainClick(event)) return false;
  const anchor = anchorInBox(event, container);
  if (anchor === null || anchor.isContentEditable) return false;
  if (!opensInThisTab(anchor)) return false;
  let url: URL;
  try {
    url = new URL(anchor.href, window.location.href);
  } catch {
    return false;
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return false;
  if (url.pathname.startsWith("//") || SERVER_ROOT.test(url.pathname)) return false;
  if (!dispatchOrigins().includes(url.origin)) return false;
  event.preventDefault();
  if (openStandaloneAgentPath(workspace, anchor, url.pathname, url.search, url.hash)) return true;
  const path = `${url.pathname}${url.search}${url.hash}`;
  navigate(path, { replace: path === current });
  return true;
}

/**
 * React click handler that applies `followInPlace` to links inside the element it is bound to
 * (`RowText.tsx`'s `DrawnText`).
 */
export function useFollowInPlace(): (event: ReactMouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const workspace = useContext(AgentWorkspaceNavigation);
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: ReactMouseEvent<HTMLElement>) => {
      if (event.defaultPrevented) return;
      if (followInPlace(event.nativeEvent, event.currentTarget, navigate, current, workspace)) {
        event.preventDefault();
      }
    },
    [current, navigate, workspace]
  );
}

/**
 * Applies `followInPlace` to every link inside `box` (`Margin.tsx`'s `DetailsDrawer`'s
 * `<aside data-details>`), heard in the bubble phase on the document after React's root listener
 * has run: a panel the page portals into `box` sits outside `box`'s React tree, so a React handler
 * on `box` never sees its clicks, while listening on the document in the bubble phase lets every
 * router `<Link>` and React `onClick` inside `box` run first and prevent the press (so a router
 * `<Link>` runs once with its own options), and still catches every plain HTML link (including one
 * detached as `closeOnLink` closes the phone sheet) via `event.composedPath()`.
 */
export function useFollowInPlaceInBox(box: RefObject<HTMLElement | null>): void {
  const navigate = useNavigate();
  const here = useLocation();
  const current = useRef(`${here.pathname}${here.search}${here.hash}`);
  current.current = `${here.pathname}${here.search}${here.hash}`;
  const navigateNow = useRef(navigate);
  navigateNow.current = navigate;
  const workspace = useContext(AgentWorkspaceNavigation);
  const workspaceNow = useRef(workspace);
  workspaceNow.current = workspace;
  useEffect(() => {
    const ownerDocument = box.current?.ownerDocument ?? document;
    const follow = (event: MouseEvent) => {
      const container = box.current;
      if (container === null) return;
      followInPlace(event, container, navigateNow.current, current.current, workspaceNow.current);
    };
    ownerDocument.addEventListener("click", follow);
    return () => ownerDocument.removeEventListener("click", follow);
  }, [box]);
}
