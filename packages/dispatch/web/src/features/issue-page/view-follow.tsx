import {
  type AnchorHTMLAttributes,
  createContext,
  type Key,
  type MouseEvent,
  type ReactElement,
  useCallback,
  useContext,
} from "react";
import { createPath, Link, resolvePath, useLocation, useNavigate } from "react-router-dom";

/**
 * What a view's rows follow their links by: one follower for each view's tree (`TreeRows`, each
 * filter's body, `RowText.tsx`'s `ViewFollower`), which reads the router once for every row of
 * the view, where each row's text and each of its router links read it for themselves.
 *
 * - `text` follows a link in a row's words in place, by the rule a text's own follower keeps
 *   (`RowText.tsx`'s `useFollowInPlace`): the text's box hands it its clicks.
 * - `link` follows a row's own link - a kind's tag, a chip, a parent's line - by react-router's
 *   own rule for its `Link` (`useLinkFollow`): such a link is drawn as the `<a href>` the `Link`
 *   renders (`rowLink`), with this as its click.
 *
 * A row drawn under no view - a case that draws one alone, today's Dashboard - reads none, and its
 * text keeps its own follower and its links their `Link`, as before.
 */
export interface ViewFollowing {
  readonly link: (event: MouseEvent<HTMLAnchorElement>) => void;
  readonly text: (event: MouseEvent<HTMLElement>) => void;
}

/** The follower of the view the reader is in, where a view stands above (`ViewFollowing`). */
export const ViewFollow = createContext<ViewFollowing | undefined>(undefined);

/** The follower of the view above, or undefined where no view stands above (`ViewFollowing`). */
export function useViewFollowing(): ViewFollowing | undefined {
  return useContext(ViewFollow);
}

/**
 * Follows a row's link by react-router's own rule for its `Link`, which this copies: its
 * `useLinkClickHandler` (`react-router-dom/dist/index.js:985-1014`, react-router-dom 6.30.6) and
 * the `shouldProcessLinkClick` it reads (`:51-61`), as the `Link` it stands in for runs it
 * (`:779-784`): nothing for a click a handler inside the link already took (`defaultPrevented`);
 * otherwise a plain left click - button 0, no key held, and no `target` but `_self` - is
 * followed in place, and replaces the reader's own entry where the link goes to the address
 * they are at, as an `<a>` does; any other click is the browser's. The link's `href` is the
 * address the `Link` was given, which it renders as is: every row's link names a path of the
 * page from its root, and the router runs at no `basename`.
 */
export function useLinkFollow(): (event: MouseEvent<HTMLAnchorElement>) => void {
  const navigate = useNavigate();
  const location = useLocation();
  return useCallback(
    (event: MouseEvent<HTMLAnchorElement>) => {
      if (event.defaultPrevented) return;
      const to = event.currentTarget.getAttribute("href");
      const target = event.currentTarget.getAttribute("target");
      if (
        to === null ||
        event.button !== 0 ||
        (target !== null && target !== "" && target !== "_self") ||
        event.metaKey ||
        event.altKey ||
        event.ctrlKey ||
        event.shiftKey
      ) {
        return;
      }
      event.preventDefault();
      navigate(to, { replace: createPath(location) === createPath(resolvePath(to)) });
    },
    [location, navigate]
  );
}

/** What a row's link is drawn with beside its address: the attributes the `<a>` carries, the
 *  page's marks among them. */
export type RowLinkProps = Omit<AnchorHTMLAttributes<HTMLAnchorElement>, "href" | "onClick"> & {
  readonly [mark: `data-${string}`]: number | string | undefined;
};

/**
 * A row's link to `to`: under a view's follower (`follow`) the `<a href>` react-router's `Link`
 * renders for it, with the same attributes in the same order, followed by the view's one handler
 * (`ViewFollowing.link`), so the row mounts no `Link` and its hooks; under none, the `Link`
 * itself. `key` keys it where it is drawn among others.
 */
export function rowLink(
  follow: ViewFollowing | undefined,
  to: string,
  props: RowLinkProps,
  key?: Key
): ReactElement {
  return follow === undefined ? (
    <Link key={key} {...props} to={to} />
  ) : (
    <a key={key} {...props} href={to} onClick={follow.link} />
  );
}
