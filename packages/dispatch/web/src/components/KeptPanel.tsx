import { type ComponentProps, createContext, type ReactNode } from "react";
import { useHeldThroughPress } from "../hooks/useHeldThroughPress";

export const PanelShown = createContext(true);
export const PanelPressed = createContext(false);

type KeptProps = Omit<
  ComponentProps<"div">,
  "aria-hidden" | "hidden" | "onPointerDownCapture" | "role"
> & {
  shown: boolean;
};

export function KeptPanel({ shown, ...panel }: KeptProps): ReactNode {
  const { held, holdThroughPress } = useHeldThroughPress(null);
  return (
    <PanelShown value={shown}>
      <PanelPressed value={held}>
        <div
          {...panel}
          aria-hidden={!shown}
          hidden={!shown}
          onPointerDownCapture={holdThroughPress}
          role="tabpanel"
        />
      </PanelPressed>
    </PanelShown>
  );
}
