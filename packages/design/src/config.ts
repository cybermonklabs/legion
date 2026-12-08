/** Application values read by the shared controls, installed before the first render. */
export interface DesignConfig {
  readonly actionBounds: { readonly sendMs: number; readonly requestMs: number };
  readonly searchMaxLength: number | null;
  readonly hoverCard?: {
    readonly contains: (target: EventTarget | null) => boolean;
    readonly openedIn: (row: Element) => boolean;
  };
}

export class DesignNotConfigured extends Error {
  constructor() {
    super("Call configureDesign before using the shared controls.");
    this.name = "DesignNotConfigured";
  }
}

let config: DesignConfig | undefined;

/** Installs the application's bounds and optional hover-card predicates in this realm. */
export function configureDesign(value: DesignConfig): void {
  config = value;
}

export function designConfig(): DesignConfig {
  if (config === undefined) throw new DesignNotConfigured();
  return config;
}
