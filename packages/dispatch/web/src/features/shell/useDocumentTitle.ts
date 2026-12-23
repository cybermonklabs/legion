import { useEffect } from "react";

export function useDocumentTitle(title: string, active = true): void {
  useEffect(() => {
    if (!active) return;
    document.title = title;
  }, [active, title]);
}
