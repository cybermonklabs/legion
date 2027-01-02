import { innermostModal, watchModals } from "@legion/design/ui";
import { useSyncExternalStore } from "react";

export function useInnermostModal(): HTMLElement | null {
  return useSyncExternalStore(watchModals, innermostModal, () => null);
}
