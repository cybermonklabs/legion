import { createContext, type ReactNode, useContext } from "react";

/** The complete looks a host supplies for controls drawn without pointer tooltips. */
export interface SurfaceLooks {
  readonly chip: {
    readonly colours: Readonly<
      Record<"resting" | "warning" | "neutral" | "blocking" | "high" | "low" | "med", string>
    >;
    readonly pillShape: string;
    /** The composer's kind chip: its shape and its control size. Each kind chip's colours come
     *  with its `pageShape` (`Chip`), from the host's own table of kinds. */
    readonly composer: {
      readonly shape: string;
      readonly control: string;
    };
  };
  readonly copyButton: { readonly look: string; readonly copied: string; readonly failed: string };
  readonly multiSelect: {
    readonly checkbox: string;
    readonly clear: string;
    readonly detail: string;
    readonly empty: string;
    readonly failure: string;
    readonly panel: string;
    readonly search: string;
    readonly trigger: string;
    readonly rowBorder: string;
    readonly rowText: string;
    readonly rowHover: string;
    readonly rowActive: string;
  };
  readonly pill: {
    readonly tones: Readonly<Record<"label" | "selected-label" | "status", string>>;
    readonly statusDot: string;
  };
  readonly refusableButton: Readonly<Record<"primary" | "secondary" | "secondary-compact", string>>;
  readonly searchBox: { readonly field: string };
  readonly splitButton: Readonly<
    Record<
      | "frame"
      | "item"
      | "key"
      | "live"
      | "liveFrame"
      | "menu"
      | "menuRule"
      | "refusedAction"
      | "refusedLive"
      | "rule"
      | "ruleRefused",
      string
    >
  >;
}

const SurfaceContext = createContext<SurfaceLooks | null>(null);

/** Supplies the host's looks; controls keep full values visible and omit pointer tooltips. */
export function SurfaceProvider({
  children,
  looks,
}: {
  children: ReactNode;
  looks: SurfaceLooks;
}): ReactNode {
  return <SurfaceContext.Provider value={looks}>{children}</SurfaceContext.Provider>;
}

export function useSurface(): SurfaceLooks | null {
  return useContext(SurfaceContext);
}

/** Whether this control may carry a pointer tooltip. */
export function useTooltips(): boolean {
  return useSurface() === null;
}
