import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { textMutedOnSurface } from "../../../dispatch/web/src/theme/shell-classes";
import type { Selection } from "../../shared/contract";
import { offeredWindows } from "./offered-windows";

/**
 * Reads ahead the page's read of each offered window other than the selection's own, into the
 * cache under the key the page's query uses for that window, so a change to it shows its answer
 * with no request. `read` reads one window with the page's own query options. The reads start
 * once the page shows its first answer (`shown`), after the frame that draws it, so they never
 * delay the page's first content; an answer that is still fresh in the cache is not read again.
 */
export function useReadAhead(
  selection: Selection,
  shown: boolean,
  read: (client: QueryClient, selection: Selection) => Promise<unknown>
) {
  const client = useQueryClient();
  const latest = useRef(read);
  useEffect(() => {
    latest.current = read;
  });
  useEffect(() => {
    if (!shown) return;
    let cancelled = false;
    // A timer set in an animation frame runs after that frame is painted.
    const frame = requestAnimationFrame(() =>
      setTimeout(() => {
        if (cancelled) return;
        for (const { hours } of offeredWindows) {
          if ("hours" in selection.window && selection.window.hours === hours) continue;
          // A read ahead that fails costs nothing: the change reads the window again.
          latest.current(client, { scope: selection.scope, window: { hours } }).catch(() => {});
        }
      })
    );
    return () => {
      cancelled = true;
      cancelAnimationFrame(frame);
    };
  }, [shown, selection, client]);
}

/** A query key without its windows: the parts that must not change for old content to stay. */
function withoutWindow(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutWindow);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value).flatMap(([name, item]) =>
      name === "window" ? [] : [[name, withoutWindow(item)]]
    )
  );
}

/**
 * The `placeholderData` of a page's query whose key holds its selection: while the new window's
 * answer is on its way, the answer of the previous read, when that read differs from this one in
 * its window alone. The page shows it marked as old under `WindowPending`. Any other change, such
 * as a change of scope, has no placeholder, so the page shows its loading state.
 */
export function previousWindow(queryKey: QueryKey) {
  const kept = hashKey([withoutWindow(queryKey)]);
  return <T,>(previous: T | undefined, query: { queryKey: QueryKey } | undefined) =>
    query && hashKey([withoutWindow(query.queryKey)]) === kept ? previous : undefined;
}

/**
 * The pending status of a window change whose answer is not in the cache. The page shows it at
 * once above the old window's content, which stays until the answer comes (dimmed by
 * `main[aria-busy]` in styles.css), and sets `aria-busy` on its `main` while it shows.
 */
export function WindowPending({ window }: { window: Selection["window"] }) {
  const offered =
    "hours" in window ? offeredWindows.find(({ hours }) => hours === window.hours) : undefined;
  return (
    <p role="status" data-window-pending="" className={`mb-3 text-sm ${textMutedOnSurface}`}>
      Reading the {offered?.name ?? "chosen window"}…
    </p>
  );
}
