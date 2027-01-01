import type { ProjectAccessPanel } from "./ProjectAccessPanel";

export interface AccessPanelParts {
  readonly ProjectAccessPanel: typeof ProjectAccessPanel;
}

export const importAccessPanel = (): Promise<AccessPanelParts> => import("./ProjectAccessPanel");
