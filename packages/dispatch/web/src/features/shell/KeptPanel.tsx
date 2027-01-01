import { type ComponentProps, createContext, type ReactNode } from "react";

export const PanelShown = createContext(true);

type KeptProps = Omit<ComponentProps<"div">, "aria-hidden" | "hidden" | "role"> & {
  shown: boolean;
};

export function KeptPanel({ shown, ...panel }: KeptProps): ReactNode {
  return (
    <PanelShown value={shown}>
      <div {...panel} aria-hidden={!shown} hidden={!shown} role="tabpanel" />
    </PanelShown>
  );
}

export function KeptView({ shown, ...view }: KeptProps): ReactNode {
  return (
    <PanelShown value={shown}>
      <div {...view} aria-hidden={!shown} hidden={!shown} />
    </PanelShown>
  );
}
