import { type ComponentProps, createContext, type ReactNode } from "react";

export const PanelShown = createContext(true);

export function KeptPanel({
  shown,
  ...panel
}: Omit<ComponentProps<"div">, "aria-hidden" | "hidden" | "role"> & { shown: boolean }): ReactNode {
  return (
    <PanelShown value={shown}>
      <div {...panel} aria-hidden={!shown} hidden={!shown} role="tabpanel" />
    </PanelShown>
  );
}
