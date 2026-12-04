import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { cutText } from "@legion/contracts/text-cut";

/**
 * The Inbox search box's cut, which its change handler makes before it navigates: at most
 * `SEARCH_QUERY_MAX` UTF-16 units, because the page's address is where the query lives and the
 * load balancer refuses a URL past 16 K on reload or a shared link. It ends on a whole character
 * (`cutText`), so a value longer than the cap never leaves half an emoji, or a lone surrogate, in
 * the address; a value that fits is written as it was typed. It is the cut `lib/page-address.ts`'s
 * `capSearchQuery` makes for every other page's query, so the two hold one rule for how long an
 * address may be.
 */
export function capSearchQuery(next: string): string {
  return cutText(next, SEARCH_QUERY_MAX);
}
