import { useEffect } from "react";

/**
 * Keeps `document.title` in sync with the given title for as long as the calling component is
 * mounted and `active`. Routed pages leave `active` alone. The mounted agent workspace passes
 * whether its route is shown, so its hidden views never replace another page's title.
 */
export function useDocumentTitle(title: string, active = true): void {
  useEffect(() => {
    if (!active) return;
    document.title = title;
  }, [active, title]);
}
