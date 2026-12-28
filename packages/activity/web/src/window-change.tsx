import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useRef } from "react";
import { textMutedOnSurface } from "../../../dispatch/web/src/theme/shell-classes";
import type { Selection } from "../../shared/contract";
import { offeredWindows } from "./offered-windows";

/**
 * Reads ahead each offered window of the selection's scope, so a change to it shows its answer
 * from the cache with no request. `observe` starts an observer of the page's read of another
 * selection, with the page's own query options, and returns the function that removes it. The
 * observers stay while the page shows the scope, so an answer read ahead stays in the cache however
 * long the reader stays on one window (TanStack Query removes only answers that no observer holds,
 * 5 minutes after the last one goes). They start once the page shows its first answer (`shown`)
 * and the frame that draws it, so the reads never delay the page's first content. They start
 * outside React and the page draws nothing for them: the page does not draw again when they start
 * or when their answers come.
 *
 * The scope is the page's query key without its windows (`queryKey`). A change of scope, or the
 * page leaving, removes the observers, and TanStack Query cancels a read ahead still on its way
 * (each read passes on its `signal`); the new scope reads ahead after its own first answer. The
 * selection's own window is read ahead too when it is an offered one: its answer is the page's
 * own, still fresh (`staleTime` in query-client.ts), so observing it sends no read, and it stays
 * after the reader changes the window. A change between windows of one scope, such as a Timeline
 * zoom, keeps every observer, so it starts no read ahead again.
 */
export function useReadAhead(
  selection: Selection,
  queryKey: QueryKey,
  shown: boolean,
  observe: (client: QueryClient, other: Selection) => () => void
) {
  const client = useQueryClient();
  const scope = hashKey([withoutWindow(queryKey)]);
  // Called from the timer below: it takes the page's latest options and scope.
  const observeOffered = useEffectEvent((window: Selection["window"]) =>
    observe(client, { scope: selection.scope, window })
  );
  // The scope whose read ahead started, and the function that removes its observers.
  const reading = useRef<{ scope: string; stop: () => void }>(undefined);
  useEffect(() => {
    if (!shown || reading.current?.scope === scope) return;
    let cancelled = false;
    // A timer set in an animation frame runs after that frame is painted.
    const frame = requestAnimationFrame(() =>
      setTimeout(() => {
        if (cancelled) return;
        const stops = offeredWindows.map(({ hours }) => observeOffered({ hours }));
        reading.current = {
          scope,
          stop: () => {
            for (const stop of stops) stop();
          },
        };
      })
    );
    return () => {
      cancelled = true;
      cancelAnimationFrame(frame);
    };
  }, [shown, scope]);
  // When the scope changes or the page leaves, the scope's observers go.
  useEffect(
    () => () => {
      if (reading.current?.scope !== scope) return;
      reading.current.stop();
      reading.current = undefined;
    },
    [scope]
  );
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
 * `main[aria-busy]` in styles.css), and sets `aria-busy` on its `main` while it shows. Its
 * `data-window-pending` names the window it reads: its hours, the window control's value for an
 * offered window, or its start and end.
 */
export function WindowPending({ window }: { window: Selection["window"] }) {
  const offered =
    "hours" in window ? offeredWindows.find(({ hours }) => hours === window.hours) : undefined;
  return (
    <p
      role="status"
      data-window-pending={"hours" in window ? window.hours : `${window.from}/${window.to}`}
      className={`mb-3 text-sm ${textMutedOnSurface}`}
    >
      Reading the {offered?.name ?? "chosen window"}…
    </p>
  );
}
