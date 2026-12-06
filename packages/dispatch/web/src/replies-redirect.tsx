import type { ReactNode } from "react";
import { Navigate } from "react-router-dom";

import { ROUTES } from "./route-data";

type RepliesEntry = Extract<(typeof ROUTES)[number], { readonly id: "replies" }>;

const replies = ROUTES.find((route): route is RepliesEntry => route.id === "replies");
if (replies === undefined) throw new Error("ROUTES holds no replies entry for RepliesRedirect");
/** Where the redirect lands: the `redirectTo` of the `replies` entry, written once, in ROUTES. */
const target = replies.redirectTo;

/**
 * The `/replies` route. The Replies page is the Inbox's Reply rows now: an old link lands on them,
 * replacing the history entry, so Back goes to the page before the link rather than to `/replies`
 * again.
 */
export function RepliesRedirect(): ReactNode {
  return <Navigate replace to={target} />;
}
