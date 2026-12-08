import { forwardRef, useContext } from "react";
import {
  createPath,
  Link,
  type LinkProps,
  UNSAFE_NavigationContext,
  useResolvedPath,
} from "react-router-dom";

import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { useWriteEntry } from "./readers-row-record";

/** The same scheme and protocol-relative forms React Router's Link treats as absolute URLs. */
const ABSOLUTE_URL = /^(?:[a-z][a-z0-9+.-]*:|\/\/)/i;

/** A Link destination, with an absolute URL normalized before route resolution, as React
 *  Router's Link does. An invalid URL, another origin or a same-origin URL outside the basename
 *  stays with Link's own handler. Basenames match without case, at a path boundary, and may
 *  keep their trailing slash (React Router's `stripBasename`). */
function localLinkPath(to: LinkProps["to"], basename: string): LinkProps["to"] | undefined {
  if (typeof to !== "string" || !ABSOLUTE_URL.test(to)) return to;
  if (typeof window === "undefined") return undefined;
  let url: URL;
  try {
    url = new URL(to.startsWith("//") ? window.location.protocol + to : to);
  } catch {
    return undefined;
  }
  if (url.origin !== window.location.origin) return undefined;
  let pathname = url.pathname;
  if (basename !== "/") {
    if (!pathname.toLowerCase().startsWith(basename.toLowerCase())) return undefined;
    const start = basename.endsWith("/") ? basename.length - 1 : basename.length;
    if (pathname.charAt(start) !== "" && pathname.charAt(start) !== "/") return undefined;
    pathname = pathname.slice(start) || "/";
  }
  return pathname + url.search + url.hash;
}

/** A view's link records the row it leaves before following its address. Modifier clicks,
 *  downloads and links opened elsewhere remain the browser's; a handled click remains its
 *  handler's. `returnTo` gives Spec's whole-decision link its statement's return address. */
export const IssueLink = forwardRef<HTMLAnchorElement, LinkProps & { returnTo?: string }>(
  function IssueLink({ onClick, reloadDocument, returnTo, to, ...props }, ref) {
    const writeEntry = useWriteEntry();
    const { basename } = useContext(UNSAFE_NavigationContext);
    const local = localLinkPath(to, basename);
    const resolved = useResolvedPath(local ?? "/", { relative: props.relative });
    return (
      <Link
        {...props}
        onClick={(event) => {
          onClick?.(event);
          if (
            event.defaultPrevented ||
            reloadDocument ||
            local === undefined ||
            !isPlainClick(event.nativeEvent) ||
            !opensInThisTab(event.currentTarget)
          ) {
            return;
          }
          if (event.currentTarget.origin !== window.location.origin) return;
          event.preventDefault();
          writeEntry(createPath(resolved), {
            preventScrollReset: props.preventScrollReset,
            relative: props.relative,
            replace: props.replace,
            returnTo,
            state: props.state,
            viewTransition: props.viewTransition,
          });
        }}
        ref={ref}
        reloadDocument={
          reloadDocument ||
          (props.download !== undefined && props.download !== null && props.download !== false)
        }
        to={to}
      />
    );
  }
);
