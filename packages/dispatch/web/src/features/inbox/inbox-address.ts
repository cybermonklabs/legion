// Which addresses draw the Inbox as the page loads (dispatch://INFRA-2918, the architect's Option
// A, dispatch://INFRA-2918/comment/3b27ef90-8e40-469b-973c-59af810c339b): those start loading the
// Inbox's code from their first byte (the head script, `head.ts`, and main.tsx). The head script
// runs this module as the document is parsed, so it imports nothing: whatever it imported would
// be written into every page's HTML.

/**
 * Whether the page at `pathname` draws the Inbox as it loads: the Inbox page (`/`), the
 * credential requests' addresses, which draw it too (`/credentials/*` but `/credentials/machine`,
 * `routeIsInbox`), and `/replies`, whose route leads to the Inbox in the commit after its first.
 * As the router matches them, without regard to case or to a trailing slash.
 */
export function inboxAtLoad(pathname: string): boolean {
  if (pathname === "/") return true;
  const path = pathname.toLowerCase().replace(/\/+$/, "");
  if (path === "/replies") return true;
  return (
    (path === "/credentials" || path.startsWith("/credentials/")) && path !== "/credentials/machine"
  );
}
