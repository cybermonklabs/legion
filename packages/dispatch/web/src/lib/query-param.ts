import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { cutText } from "@legion/contracts/text-cut";

/**
 * The Inbox search box's cut, which its change handler makes before it navigates: at most
 * `SEARCH_QUERY_MAX` UTF-16 units, because the page's address is where the query lives and the
 * load balancer refuses a URL past 16 K on reload or a shared link. It ends on a whole character
 * (`cutText`) at every length, since the box's `maxlength` can hand over a text already cut inside
 * a pair. It is the cut `lib/page-address.ts`'s `capSearchQuery` makes for every other page.
 */
export function capSearchQuery(next: string): string {
  return cutText(next, SEARCH_QUERY_MAX);
}
